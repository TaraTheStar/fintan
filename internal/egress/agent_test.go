// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// bind is the message by which ssh shows an agent a session's host.
func bind(t *testing.T, host ssh.Signer, session []byte, forwarding bool) []byte {
	t.Helper()
	sig, err := host.Sign(rand.Reader, session)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.Marshal(struct {
		Host, Session, Signature []byte
		Forwarding               bool
	}{host.PublicKey().Marshal(), session, ssh.Marshal(sig), forwarding})
}

func signInData(session []byte, user, method string, key ssh.PublicKey, rest []byte) []byte {
	return ssh.Marshal(signIn{Session: session, Type: signInType, User: user, Service: "ssh-connection", Method: method, Signed: true,
		Algo: key.Type(), Key: key.Marshal(), Rest: rest})
}

// An agent that signed whatever it was asked to would let a container sign
// in anywhere the key is good. This one signs in to the host the key is
// for, as the user it is for, and nothing else.
func TestTheAgentSignsInToItsOwnHostOnly(t *testing.T) {
	b, _ := testBroker(t, nil)
	l, err := b.Open(Holder{Name: "test", Grows: true, Agent: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	mine, host, other := newSigner(t), newSigner(t), newSigner(t)
	locked := false
	held := SSHKey{Name: "GIT", User: "git", Public: mine.PublicKey(), Host: host.PublicKey(), Signer: func() (ssh.Signer, error) {
		if locked {
			return nil, errors.New("locked")
		}
		return mine, nil
	}}
	if err := l.SetKeys(map[string]SSHKey{"git.example:22": held}); err != nil {
		t.Fatal(err)
	}
	dial := func() agent.ExtendedAgent {
		c, err := net.Dial("unix", filepath.Join(l.Agent(), AgentSocket))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return agent.NewClient(c)
	}
	list, err := dial().List()
	if err != nil || len(list) != 1 || string(list[0].Blob) != string(mine.PublicKey().Marshal()) {
		t.Fatalf("the agent lists %v, %v", list, err)
	}

	session, pub := []byte("a-session-0123456789"), mine.PublicKey()
	plain := signInData(session, "git", "publickey", pub, nil)
	hostbound := func(h ssh.Signer) []byte {
		return signInData(session, "git", "publickey-hostbound-v00@openssh.com", pub, ssh.Marshal(struct{ H []byte }{h.PublicKey().Marshal()}))
	}
	// The real host's key over another's signature.
	forged := ssh.Marshal(struct {
		Host, Session, Signature []byte
		Forwarding               bool
	}{host.PublicKey().Marshal(), session, func() []byte { s, _ := other.Sign(rand.Reader, session); return ssh.Marshal(s) }(), false})

	for _, c := range []struct {
		name  string
		binds [][]byte
		data  []byte
		signs bool
	}{
		{"the host it is for", [][]byte{bind(t, host, session, false)}, plain, true},
		{"the same, bound to the host", [][]byte{bind(t, host, session, false)}, hostbound(host), true},
		{"no host shown", nil, plain, false},
		{"another host", [][]byte{bind(t, other, session, false)}, plain, false},
		{"the host's key without its signature", [][]byte{forged}, plain, false},
		{"a forwarded agent", [][]byte{bind(t, host, session, true)}, plain, false},
		{"a second session on one connection", [][]byte{bind(t, host, session, false), bind(t, other, []byte("another"), false)}, plain, false},
		{"a signature for another session", [][]byte{bind(t, host, []byte("another"), false)}, plain, false},
		{"bound to a host that is not the session's", [][]byte{bind(t, host, session, false)}, hostbound(other), false},
		{"another user", [][]byte{bind(t, host, session, false)}, signInData(session, "root", "publickey", pub, nil), false},
		{"something that is no sign-in", [][]byte{bind(t, host, session, false)}, []byte("SSHSIG a commit, say"), false},
		{"another method", [][]byte{bind(t, host, session, false)}, signInData(session, "git", "hostbased", pub, nil), false},
		{"text after the sign-in", [][]byte{bind(t, host, session, false)}, signInData(session, "git", "publickey", pub, []byte("more")), false},
	} {
		a := dial()
		for _, m := range c.binds {
			// A refusal is the agent's to give here or at the signature.
			a.Extension(bindExtension, m)
		}
		sig, err := a.Sign(pub, c.data)
		if (err == nil) != c.signs {
			t.Errorf("%s: %v", c.name, err)
		}
		if err == nil && pub.Verify(c.data, sig) != nil {
			t.Errorf("%s: the signature is not the key's", c.name)
		}
	}

	// A key the agent does not hold, and an agent told to do more than sign.
	a := dial()
	a.Extension(bindExtension, bind(t, host, session, false))
	if _, err := a.Sign(other.PublicKey(), signInData(session, "git", "publickey", other.PublicKey(), nil)); err == nil {
		t.Error("signed with a key it was not given")
	}
	_, more, _ := ed25519.GenerateKey(rand.Reader)
	if a.Add(agent.AddedKey{PrivateKey: more}) == nil || a.RemoveAll() == nil || a.Lock([]byte("x")) == nil {
		t.Error("a container changed the agent")
	}

	locked = true
	if _, err := a.Sign(pub, plain); err == nil {
		t.Error("signed with a key that could not be opened")
	}
	locked = false
	if _, err := a.Sign(pub, plain); err != nil {
		t.Errorf("once it could be opened again: %v", err)
	}
	// Taken back, for a connection that was already bound.
	l.SetKeys(nil)
	if _, err := a.Sign(pub, plain); err == nil {
		t.Error("signed with a key that was taken back")
	}
	dir := l.Agent()
	l.Close()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent is left behind: %v", err)
	}
}

// A session signed in with a key stays signed in, so taking the key back
// cuts it, though its host may still be reached.
func TestTakingAKeyBackCutsItsHost(t *testing.T) {
	b, _ := testBroker(t, nil)
	far, near := net.Pipe()
	defer far.Close()
	b.DialContext = func(context.Context, string, string) (net.Conn, error) { return near, nil }
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"git.example:22"}, Grows: true, Agent: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	mine := newSigner(t)
	k := SSHKey{Name: "GIT", User: "git", Public: mine.PublicKey(), Host: newSigner(t).PublicKey(), Signer: func() (ssh.Signer, error) { return mine, nil }}
	l.SetKeys(map[string]SSHKey{"git.example:22": k})
	c, err := net.Dial("unix", l.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte("CONNECT git.example:22 HTTP/1.1\r\nHost: git.example:22\r\n\r\n"))
	buf := make([]byte, 256)
	if n, err := c.Read(buf); err != nil || !strings.Contains(string(buf[:n]), " 200 ") {
		t.Fatalf("%q %v", buf[:n], err)
	}
	// The same key again changes nothing.
	l.SetKeys(map[string]SSHKey{"git.example:22": k})
	go far.Write([]byte("still"))
	if n, err := c.Read(buf); err != nil || string(buf[:n]) != "still" {
		t.Fatalf("given again: %q %v", buf[:n], err)
	}
	l.SetKeys(nil)
	if _, err := c.Read(buf); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("after the key was taken back the session went on: %v", err)
	}
}

func TestAHostIsAskedForItsKey(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host := newSigner(t)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			cfg := &ssh.ServerConfig{NoClientAuth: true}
			cfg.AddHostKey(host)
			go func() { defer c.Close(); ssh.NewServerConn(c, cfg) }()
		}
	}()
	b, _ := testBroker(t, nil)
	b.DialContext = func(ctx context.Context, n, addr string) (net.Conn, error) {
		if addr != "git.example:22" {
			return nil, errors.New("asked for " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, n, ln.Addr().String())
	}
	got, err := b.HostKey(context.Background(), "git.example:22")
	if err != nil || string(got.Marshal()) != string(host.PublicKey().Marshal()) {
		t.Errorf("the host's key: %v, %v", got, err)
	}
	if _, err := b.HostKey(context.Background(), "nothing.example:22"); err == nil {
		t.Error("a host that cannot be reached gave a key")
	}
	// The default dialer, which is what a box uses.
	if _, err := (&Broker{}).HostKey(context.Background(), ln.Addr().String()); err == nil {
		t.Error("a host on this machine was asked")
	}
}
