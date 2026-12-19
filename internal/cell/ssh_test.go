// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/TaraTheStar/fintan/internal/egress"
	"github.com/TaraTheStar/fintan/internal/guard"
)

// gitServer is an SSH server on this machine with one git repository. It
// lets in one key as one user, and runs git for it and nothing else.
type gitServer struct {
	addr string
	mu   sync.Mutex
	ins  int
}

func newGitServer(t *testing.T, host ssh.Signer, allowed ssh.PublicKey, repo string) *gitServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	g := &gitServer{addr: ln.Addr().String()}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() == "git" && bytes.Equal(k.Marshal(), allowed.Marshal()) {
			return nil, nil
		}
		return nil, errors.New("not let in")
	}}
	cfg.AddHostKey(host)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(c, cfg, repo)
		}
	}()
	return g
}

func (g *gitServer) signedIn() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ins
}

func (g *gitServer) serve(c net.Conn, cfg *ssh.ServerConfig, repo string) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	g.mu.Lock()
	g.ins++
	g.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, requests, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for r := range requests {
				var m struct{ Command string }
				if r.Type != "exec" || ssh.Unmarshal(r.Payload, &m) != nil {
					r.Reply(r.Type == "env", nil)
					continue
				}
				r.Reply(true, nil)
				verb, _, _ := strings.Cut(m.Command, " ")
				status := make([]byte, 4)
				if verb != "git-upload-pack" && verb != "git-receive-pack" {
					binary.BigEndian.PutUint32(status, 1)
				} else {
					cmd := exec.Command("git", strings.TrimPrefix(verb, "git-"), repo)
					cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
					if err := cmd.Run(); err != nil {
						binary.BigEndian.PutUint32(status, 1)
					}
				}
				ch.SendRequest("exit-status", false, status)
				return
			}
		}()
	}
}

// A repository is cloned and pushed to over SSH from a container that never
// holds the key. The key signs in to its own host and to no other, and the
// container left from one daemon finds the agent of the next.
func TestRealContainerPushesWithAKeyItNeverHolds(t *testing.T) {
	if os.Getenv("FINTAN_TEST_PODMAN_NET") == "" {
		t.Skip("set FINTAN_TEST_PODMAN_NET=1 to reach the internet from a container")
	}
	m, p := realManager(t, Limits{Memory: 512 << 20, Processes: 128})
	withBroker(t, m, p)
	repo := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Skipf("no git on this machine: %v %s", err, out)
	}
	mine, hostKey, strangerKey := testSigner(t), testSigner(t), testSigner(t)
	host := newGitServer(t, hostKey, mine.PublicKey(), repo)
	stranger := newGitServer(t, strangerKey, mine.PublicKey(), repo)

	// Where git.example leads, so that another can be put in its place.
	var mu sync.Mutex
	leads := host
	broker := func() *egress.Broker {
		return &egress.Broker{Dir: filepath.Join(filepath.Dir(p.Rootfs), "ssh"), DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			to := leads
			mu.Unlock()
			switch addr {
			case "git.example:22":
				return (&net.Dialer{}).DialContext(ctx, network, to.addr)
			case "stranger.example:22":
				return (&net.Dialer{}).DialContext(ctx, network, stranger.addr)
			}
			return guard.Dial(nil)(ctx, network, addr)
		}}
	}
	m.Open = brokerLeases(broker())
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1", Range: 4}
	var lockMu sync.Mutex
	locked := false
	key := SSHKey{Host: "git.example:22", User: "git", Name: "GIT_KEY", Public: mine.PublicKey(), HostKey: hostKey.PublicKey(),
		Signer: func() (ssh.Signer, error) {
			lockMu.Lock()
			defer lockMu.Unlock()
			if locked {
				return nil, errors.New("locked")
			}
			return mine, nil
		}}

	res, err := m.Run(ctx, k, nil, "apk add --no-cache git openssh-client 2>&1 | tail -3")
	if err != nil || len(res.Refused) == 0 {
		t.Fatalf("finding the image's mirror: %q %v", res.Output, err)
	}
	mirror := res.Refused[0].Host
	// The key is given before ssh is installed, so installing it has to
	// leave the configuration be.
	given := Given{Hosts: []string{mirror}, Keys: []SSHKey{key}}
	run := func(g Given, command string) Result {
		t.Helper()
		res, err := m.RunGiven(ctx, k, g, command)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run(given, "apk add --no-cache git openssh-client >/dev/null 2>&1; echo $?"); res.Output != "0\n" {
		t.Fatalf("installing git and ssh: %q", res.Output)
	}

	// Enough to take more than one read, both ways.
	res = run(given, `set -e
git config --global init.defaultBranch main
git clone -q git@git.example:repo.git r 2>&1 | grep -v 'empty repository' || true
cd r
git config user.name Someone && git config user.email someone@example.com
head -c 3000000 /dev/urandom > big && sha256sum big | cut -d' ' -f1 > /work/sum
git add big && git commit -q -m one
git push -q origin HEAD:main 2>&1
cd .. && git clone -q git@git.example:repo.git again 2>&1
[ "$(sha256sum again/big | cut -d' ' -f1)" = "$(cat /work/sum)" ] && echo same`)
	if res.ExitCode != 0 || res.Output != "same\n" {
		t.Fatalf("clone, push and clone again: exit %d, %q", res.ExitCode, res.Output)
	}
	if out, err := exec.Command("git", "-C", repo, "log", "--format=%s", "main").Output(); err != nil || string(out) != "one\n" {
		t.Errorf("the repository has %q, %v", out, err)
	}

	// Nothing of the private half is in the container, and the directory
	// the agent is in cannot be written.
	res = run(given, "grep -rl 'PRIVATE KEY' /etc /root /work /tmp /run 2>/dev/null | wc -l; touch /run/fintan/x 2>/dev/null; echo $?")
	if res.Output != "0\n1\n" {
		t.Errorf("in the container: %q", res.Output)
	}

	// A host it reaches that would take the same key is not signed in to.
	before := stranger.signedIn()
	strange := given
	strange.Hosts = []string{"stranger.example:22"}
	res = run(strange, `SSH_AUTH_SOCK=/run/fintan/agent ssh -o BatchMode=yes -o StrictHostKeyChecking=no -o "ProxyCommand=/usr/local/libexec/fintan-connect %h %p" git@stranger.example git-upload-pack 2>&1; echo $?`)
	if stranger.signedIn() != before || !strings.Contains(res.Output, "255\n") {
		t.Errorf("the key signed in to a host it is not for: %q", res.Output)
	}
	// Nor is another host in its own host's place.
	mu.Lock()
	leads = stranger
	mu.Unlock()
	res = run(given, "ssh -o BatchMode=yes git@git.example git-upload-pack 2>&1; echo $?")
	if stranger.signedIn() != before || !strings.Contains(res.Output, "Host key verification failed") {
		t.Errorf("another host in its place: %q", res.Output)
	}
	mu.Lock()
	leads = host
	mu.Unlock()

	// With the key locked, and with it taken back while the host is still
	// one the container reaches.
	const ask = "git ls-remote git@git.example:repo.git 2>&1 | grep -c refs/heads/main"
	lockMu.Lock()
	locked = true
	lockMu.Unlock()
	if res := run(given, ask); res.Output != "0\n" {
		t.Errorf("with the key locked: %q", res.Output)
	}
	lockMu.Lock()
	locked = false
	lockMu.Unlock()
	if res := run(given, ask); res.Output != "1\n" {
		t.Errorf("with the key back: %q", res.Output)
	}
	if res := run(Given{Hosts: []string{"git.example:22"}}, ask); res.Output != "0\n" {
		t.Errorf("after it was taken back: %q", res.Output)
	}

	// The box starts again: its sockets are made anew, at the same paths,
	// and the container it left stopped is started with them.
	m.Close()
	os.RemoveAll(filepath.Join(filepath.Dir(p.Rootfs), "ssh"))
	next := &Manager{Runner: p, Box: m.Box, Image: m.Image, Limits: m.Limits, Idle: m.Idle, Open: brokerLeases(broker())}
	defer next.Close()
	if res, err := next.RunGiven(ctx, k, given, ask); err != nil || res.Output != "1\n" {
		t.Errorf("after the box started again: %q %v", res.Output, err)
	}
}
