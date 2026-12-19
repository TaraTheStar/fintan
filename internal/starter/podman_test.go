// SPDX-License-Identifier: AGPL-3.0-or-later

package starter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/egress"
)

// The command itself, with real containers behind it, as a daemon finds it.
// Both run as this account: that two accounts may is for a machine where
// somebody can make them.
func TestRealProcessStartsContainers(t *testing.T) {
	if os.Getenv("FINTAN_TEST_PODMAN") == "" {
		t.Skip("set FINTAN_TEST_PODMAN=1 to start containers")
	}
	if os.Getenv("FINTAN_TEST_PODMAN_NET") == "" {
		t.Skip("set FINTAN_TEST_PODMAN_NET=1 to reach the internet from a container")
	}
	bin, err := filepath.Abs("../../bin/fintan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("bin/fintan is not built (run `make`): %v", err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// Beside the binary, as a socket's path has to be short and rootless
	// podman may not be able to mount from the temporary directory.
	dir, err := os.MkdirTemp(filepath.Dir(bin), "st-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ask, conf := filepath.Join(dir, "ask"), filepath.Join(dir, "fintan.toml")
	if err := os.WriteFile(conf, fmt.Appendf(nil, `data_dir = %q
[model]
endpoint = "http://127.0.0.1:1/v1"
model = "m"
[containers]
image = "docker.io/library/alpine:3"
socket = %q
asked_by = %q
`, filepath.Join(dir, "data"), ask, me.Username), 0o600); err != nil {
		t.Fatal(err)
	}

	c := Dial(ask)
	ctx := context.Background()
	var running *exec.Cmd
	var said bytes.Buffer
	begin := func() {
		t.Helper()
		said.Reset()
		running = exec.Command(bin, "containers", "-config", conf, "-state", filepath.Join(dir, "state"))
		running.Stderr = &said
		if err := running.Start(); err != nil {
			t.Fatal(err)
		}
		for range 200 {
			if _, err := c.List(ctx); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		running.Process.Kill()
		running.Wait()
		t.Fatalf("it does not answer: %s", said.String())
	}
	begin()

	broker := &egress.Broker{Listen: c.Listen}
	m := &cell.Manager{Runner: c, Box: "b", Image: "unused", Idle: time.Hour, Open: func(n string, _ func(string, bool)) (cell.Lease, error) {
		l, err := broker.Open(egress.Holder{Name: n, Agent: strings.TrimPrefix(n, "fintan-"), Grows: true})
		if err != nil {
			return nil, err
		}
		return bare{l}, nil
	}}
	var b [4]byte
	rand.Read(b[:])
	k := cell.Key{Person: "p1", Conversation: hex.EncodeToString(b[:]), Range: 0}
	t.Cleanup(func() {
		m.Close()
		infos, err := c.List(ctx)
		if err != nil {
			t.Errorf("look for what is left: %v", err)
		}
		for _, in := range infos {
			if in.Running {
				t.Errorf("%s runs on after the daemon closed", in.Name)
			}
			if err := c.Remove(ctx, in.Name); err != nil {
				t.Error(err)
			}
		}
		if err := c.RemoveKeep(ctx, m.KeepName(k.Person)); err != nil {
			t.Error(err)
		}
		running.Process.Signal(os.Interrupt)
		if err := running.Wait(); err != nil {
			t.Errorf("it ended with %v: %s", err, said.String())
		}
	})
	do := func(command string) string {
		t.Helper()
		res, err := m.Run(ctx, k, []string{"cdn.alpinelinux.org:443", "dl-cdn.alpinelinux.org:443"}, command)
		if err != nil {
			t.Fatalf("Run(%q): %v\n%s", command, err, said.String())
		}
		return res.Output
	}

	// The network, over a socket that process made and this one answers on.
	if out := do("apk add --no-cache openssh-client-default >/tmp/log 2>&1 || cat /tmp/log; command -v ssh-add"); strings.TrimSpace(out) != "/usr/bin/ssh-add" {
		t.Fatalf("installing over the broker: %q", out)
	}
	// And the agent, from a user of the container's own.
	const agent = "SSH_AUTH_SOCK=" + cell.AgentPath + "/" + egress.AgentSocket + " ssh-add -l 2>&1; echo kept > /work/note"
	if out := do(agent); !strings.Contains(out, "no identities") {
		t.Errorf("the agent: %q", out)
	}

	// Killed, with no chance to put anything away, and begun again.
	running.Process.Kill()
	running.Wait()
	if _, err := m.Run(ctx, k, nil, "true"); err == nil {
		t.Error("a command ran with nothing to run it")
	}
	begin()
	if out := do("cat /work/note"); out != "kept\n" {
		t.Errorf("the container's files after a restart: %q", out)
	}
	if out := do(agent); !strings.Contains(out, "no identities") {
		t.Errorf("the agent after a restart: %q", out)
	}
	if out := do("apk add --no-cache curl >/tmp/log 2>&1 || cat /tmp/log; command -v curl"); strings.TrimSpace(out) != "/usr/bin/curl" {
		t.Errorf("the network after a restart: %q", out)
	}
}
