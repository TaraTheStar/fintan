// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// SSHKey is an SSH key a lease signs with on a container's behalf, for one
// user at one host. The container asks for a signature over the lease's
// agent socket and never holds the key.
//
// An ordinary agent signs whatever it is asked to, so whoever can ask can
// sign in anywhere the key is good. This one does not. Before it signs, the
// ssh program has to show it which host the session is with, in a message
// that host's own key has signed, and what is signed has to be a sign-in to
// that session as that user. So a key held for one host cannot be used at
// another, whatever runs in the container and whatever it claims.
type SSHKey struct {
	// Name is what the secret is called, for the journal.
	Name string
	// User is who it signs in as.
	User string
	// Public is the key's public half.
	Public ssh.PublicKey
	// Host is the key the host proves itself with. It is what decides
	// where a signature is good, and not the host's name.
	Host ssh.PublicKey
	// Signer opens the key. It is asked at each signature and what it
	// returns is not kept.
	Signer func() (ssh.Signer, error)
}

func (k SSHKey) valid() error {
	if k.Public == nil || k.Host == nil || k.User == "" || k.Signer == nil {
		return errors.New("an SSH key needs its public half, the user and the key of the host it is for, and a way to open it")
	}
	return nil
}

// AgentSocket is the name of the agent's socket in the directory Agent
// answers with.
const AgentSocket = "agent"

// serveAgent answers on a lease's agent socket until the lease closes.
func (l *Lease) serveAgent(ln net.Listener, dir string) {
	l.agent.dir, l.agent.ln = dir, ln
	l.wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !l.agent.hold(c) {
				c.Close()
				return
			}
			l.wg.Go(func() {
				defer l.agent.drop(c)
				_ = agent.ServeAgent(&signer{lease: l}, &agentConn{Conn: c})
			})
		}
	})
}

// agentState is what a lease holds for SSH.
type agentState struct {
	dir string
	ln  net.Listener

	mu     sync.Mutex
	keys   map[string]SSHKey // by host:port
	conns  map[net.Conn]bool
	closed bool
}

// agentConns is how many programs may talk to one agent at once. A
// container is limited in its processes, and not always.
const agentConns = 64

func (a *agentState) hold(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	if len(a.conns) >= agentConns {
		// One turned away is closed by its server at once.
		c.SetDeadline(time.Now())
	}
	if a.conns == nil {
		a.conns = map[net.Conn]bool{}
	}
	a.conns[c] = true
	return true
}

func (a *agentState) drop(c net.Conn) {
	a.mu.Lock()
	delete(a.conns, c)
	a.mu.Unlock()
	c.Close()
}

func (a *agentState) close() {
	if a.ln == nil {
		return
	}
	a.mu.Lock()
	a.closed, a.keys = true, nil
	for c := range a.conns {
		c.Close()
	}
	a.mu.Unlock()
	a.ln.Close()
}

func (a *agentState) list() []SSHKey {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]SSHKey, 0, len(a.keys))
	for _, k := range a.keys {
		out = append(out, k)
	}
	slices.SortFunc(out, func(x, y SSHKey) int { return bytes.Compare(x.Public.Marshal(), y.Public.Marshal()) })
	return out
}

// Agent is the directory the lease's SSH agent listens in, to be mounted
// into its container, or empty when the lease was opened without one.
func (l *Lease) Agent() string { return l.agent.dir }

// SetKeys replaces the SSH keys the lease signs with, each for one
// host:port. A key taken away signs nothing more, and what is open to its
// host is cut, since a session that was signed in stays so for as long as
// it is open.
func (l *Lease) SetKeys(keys map[string]SSHKey) error {
	if len(keys) > 0 && l.agent.ln == nil {
		return errors.New("this lease has no SSH agent")
	}
	next := make(map[string]SSHKey, len(keys))
	for target, k := range keys {
		norm, err := Normalize(target)
		if err != nil {
			return err
		}
		if err := k.valid(); err != nil {
			return fmt.Errorf("the key %s: %w", k.Name, err)
		}
		next[norm] = k
	}
	l.agent.mu.Lock()
	gone := map[string]bool{}
	for target, old := range l.agent.keys {
		if now, ok := next[target]; !ok || !bytes.Equal(now.Public.Marshal(), old.Public.Marshal()) {
			gone[target] = true
		}
	}
	if !l.agent.closed {
		l.agent.keys = next
	}
	l.agent.mu.Unlock()
	if len(gone) > 0 {
		l.cut(func(target string) bool { return gone[target] })
	}
	return nil
}

// signer answers one connection to a lease's agent.
type signer struct {
	lease *Lease
	// session and host are what the connection was bound to: the session
	// it is for, and the key of the host at the other end of it.
	session, host []byte
	// spoiled is set once the connection was bound in a way that is not
	// one ssh program signing in to one host. Nothing is signed after.
	spoiled bool
}

var (
	errAgent    = errors.New("this agent only signs in to the hosts its keys are for")
	errUnproven = errors.New("the host was not shown to be one a key here is for")
)

func (s *signer) List() ([]*agent.Key, error) {
	var out []*agent.Key
	for _, k := range s.lease.agent.list() {
		out = append(out, &agent.Key{Format: k.Public.Type(), Blob: k.Public.Marshal(), Comment: k.Name})
	}
	return out, nil
}

// bindExtension is how ssh tells an agent which host a session is with.
const bindExtension = "session-bind@openssh.com"

// Extension takes the one message this agent knows beside listing and
// signing: the session's identity and the host's signature over it.
func (s *signer) Extension(kind string, contents []byte) ([]byte, error) {
	if kind != bindExtension {
		return nil, agent.ErrExtensionUnsupported
	}
	var m struct {
		Host, Session, Signature []byte
		Forwarding               bool
	}
	if err := ssh.Unmarshal(contents, &m); err != nil {
		s.spoiled = true
		return nil, errUnproven
	}
	// A session that forwards the agent would let the far host ask for
	// signatures of its own. A second session on one connection is what
	// forwarding looks like from here.
	if m.Forwarding || s.session != nil && !bytes.Equal(s.session, m.Session) {
		s.spoiled = true
		return nil, errUnproven
	}
	host, err := ssh.ParsePublicKey(m.Host)
	if err != nil {
		s.spoiled = true
		return nil, errUnproven
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(m.Signature, &sig); err != nil || len(m.Session) == 0 || host.Verify(m.Session, &sig) != nil {
		s.spoiled = true
		return nil, errUnproven
	}
	s.session, s.host = m.Session, m.Host
	return agentSucceeded, nil
}

// agentSucceeded is the agent protocol's answer for a request that worked
// and returns nothing.
var agentSucceeded = []byte{6}

// signIn is what a client signs to sign in with a key, as the SSH
// protocol lays it out. Rest is the host's key again, in the form of the
// method that binds a signature to it.
type signIn struct {
	Session []byte
	Type    byte
	User    string
	Service string
	Method  string
	Signed  bool
	Algo    string
	Key     []byte
	Rest    []byte `ssh:"rest"`
}

const signInType = 50

// SignWithFlags signs a sign-in, and nothing else, for the session the
// connection was bound to.
func (s *signer) SignWithFlags(key ssh.PublicKey, data []byte, _ agent.SignatureFlags) (*ssh.Signature, error) {
	if s.spoiled || s.session == nil {
		return nil, errUnproven
	}
	blob := key.Marshal()
	var m signIn
	if err := ssh.Unmarshal(data, &m); err != nil || m.Type != signInType || !m.Signed || m.Service != "ssh-connection" {
		return nil, errAgent
	}
	switch m.Method {
	case "publickey":
		if len(m.Rest) != 0 {
			return nil, errAgent
		}
	case "publickey-hostbound-v00@openssh.com":
		var bound struct{ Host []byte }
		if err := ssh.Unmarshal(m.Rest, &bound); err != nil || !bytes.Equal(bound.Host, s.host) {
			return nil, errAgent
		}
	default:
		return nil, errAgent
	}
	if !bytes.Equal(m.Session, s.session) || !bytes.Equal(m.Key, blob) {
		return nil, errAgent
	}
	for _, k := range s.lease.agent.list() {
		// One key may be held for more than one host, so all are looked at.
		if !bytes.Equal(k.Public.Marshal(), blob) || !bytes.Equal(k.Host.Marshal(), s.host) || k.User != m.User {
			continue
		}
		with, err := k.Signer()
		if err != nil || !bytes.Equal(with.PublicKey().Marshal(), blob) {
			s.lease.log.Info("egress key could not be opened", "for", s.lease.holder.Name, "lease", s.lease.holder.ID, "key", k.Name)
			return nil, errors.New("the key cannot be opened now")
		}
		s.lease.log.Info("egress signed in", "for", s.lease.holder.Name, "lease", s.lease.holder.ID, "key", k.Name)
		return with.Sign(nil, data)
	}
	return nil, errUnproven
}

func (s *signer) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return s.SignWithFlags(key, data, 0)
}

// The rest of an agent's work is its owner's, and nobody at this socket is.

func (s *signer) Add(agent.AddedKey) error       { return errAgent }
func (s *signer) Remove(ssh.PublicKey) error     { return errAgent }
func (s *signer) RemoveAll() error               { return errAgent }
func (s *signer) Lock([]byte) error              { return errAgent }
func (s *signer) Unlock([]byte) error            { return errAgent }
func (s *signer) Signers() ([]ssh.Signer, error) { return nil, errAgent }

// HostKey asks a host which key it proves itself with, and signs in to
// nothing. It goes through the dialer everything else of the broker's does,
// so it reaches no address on the home network.
func (b *Broker) HostKey(ctx context.Context, target string) (ssh.PublicKey, error) {
	norm, err := Normalize(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	c, err := b.dialer()(ctx, "tcp", norm)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if d, ok := ctx.Deadline(); ok {
		c.SetDeadline(d)
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	var got ssh.PublicKey
	seen := errors.New("seen")
	_, _, _, err = ssh.NewClientConn(c, norm, &ssh.ClientConfig{
		// Asked for in the order ssh prefers them. The one it answers with
		// is the one pinned, and ssh is then told to accept no other.
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got = key
			return seen
		},
	})
	if got == nil {
		if err == nil {
			err = errors.New("it named no key")
		}
		return nil, fmt.Errorf("the host did not answer as an SSH server: %w", err)
	}
	return got, nil
}
