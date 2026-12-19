// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaraTheStar/azoth/netsec"
	"github.com/TaraTheStar/fintan/internal/guard"
)

// handshakeTimeout bounds how long a connection may take to send its CONNECT
// line. After the tunnel is established there is no deadline — a long-lived
// stream is the point — so this covers only the part the broker parses.
const handshakeTimeout = 30 * time.Second

// Broker mints proxy endpoints, one for each container. It holds no list of
// its own: every decision belongs to a Lease.
type Broker struct {
	// Dir is where the sockets are made. It is created 0700 on first use:
	// a socket's access control is filesystem permissions plus the fact that
	// the only thing holding the other end is one container's forwarder.
	Dir string
	// Listen makes a lease's sockets in some other way than in Dir. nil
	// means in Dir.
	Listen func(agent string) (*Endpoint, error)
	// Log receives the named refusals: what a container tried to reach, and
	// why not. nil means slog.Default().
	Log *slog.Logger
	// DialContext overrides how an allowed upstream is reached. nil means the
	// guarded dialer, which resolves the name, refuses every private address
	// and every network this machine is on, and dials the address it checked.
	// Tests inject a fake to drive the tunnel without touching the network.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// Roots is what a host with a login is checked against. nil means the
	// machine's own. Tests set it to reach a server they made.
	Roots *x509.CertPool
}

// Holder says what a Lease is held for: one conversation's container, or one
// run of a task. ID and Name are for the journal only. What is authorised is
// Hosts, and which lease a connection belongs to is the socket it came in on.
type Holder struct {
	ID    string   // for journal lines; "" means the socket's own name
	Name  string   // for journal lines
	Hosts []string // every host:port the lease permits when it opens
	// Grows says the list may be changed with Set while the lease is open,
	// and so may be empty to begin with: a conversation's container starts
	// with nothing and is given hosts as its person approves them. A lease
	// that does not grow and names no host is refused, as before.
	Grows bool
	// Agent names the directory of an SSH agent to be opened with the
	// lease. It is a short name of the holder's own, the same each time,
	// and no two leases open at once may share one. Empty means no agent.
	Agent string
	// Refused is told each host:port a connection asked for and did not
	// get: Ungiven for one that is not on the list, Home for one that is on
	// it and resolves to the home network or this machine. It is how a
	// refusal reaches the person whose container it was, since the log is
	// the operator's and names no host. It is called on the connection's
	// own goroutine and must not block.
	Refused func(target string, why Refusal)
}

// Refusal is why the broker turned a connection away.
type Refusal int

const (
	// Ungiven is a host the container was not given.
	Ungiven Refusal = iota
	// Home is a host that was given and is an address on the home network
	// or on this machine, which no person's approval opens.
	Home
)

// Open makes a new unix socket for one holder and starts serving CONNECT on
// it, deciding against that holder's hosts alone. Closing the Lease takes the
// reach away entirely.
//
// The socket is what says whose connection this is. Containers on a network
// all look alike by address, so the source address cannot say; a token handed
// to the container could, but it would have to reach the container through
// its configuration or a proxy address, both of which podman records and
// tools print, and a container that had held two could present the older.
// Which socket a connection arrived on is a fact about what exists and not a
// check that has to be made correctly, and it is taken away by closing a
// listener.
//
// What it costs: a unix socket's path is limited to about 108 bytes, so the
// name is eight hex characters, random so that one is not guessed from
// another.
func (b *Broker) Open(f Holder) (*Lease, error) {
	policy := NewPolicy(f.Hosts)
	// A holder with no hosts gets no endpoint at all. Refusing here means a
	// mistake upstream cannot make a socket that permits nothing and so
	// suggest that the container should have a network.
	if policy.Empty() && !f.Grows {
		return nil, fmt.Errorf("%q (%q) names no host to reach: no broker endpoint is made, and the container has no network", f.ID, f.Name)
	}
	listen := b.Listen
	if listen == nil {
		listen = func(agent string) (*Endpoint, error) { return Listen(b.Dir, agent) }
	}
	end, err := listen(f.Agent)
	if err != nil {
		return nil, err
	}
	if f.ID == "" {
		f.ID = strings.TrimSuffix(filepath.Base(end.Socket), ".sock")
	}

	l := &Lease{
		holder: f,
		policy: policy,
		end:    end,
		log:    b.logger(),
		dial:   b.dialer(),
		roots:  b.Roots,
	}
	if end.Agent != nil {
		l.serveAgent(end.Agent, end.AgentDir)
	}
	l.srv = &http.Server{
		Handler:           http.HandlerFunc(l.serve),
		ReadHeaderTimeout: handshakeTimeout,
		IdleTimeout:       handshakeTimeout,
		MaxHeaderBytes:    connectHeader,
		// The tunnel outlives the request, so the server's own error log would
		// otherwise narrate every hijacked connection as a surprise.
		ErrorLog: nil,
	}
	l.wg.Go(func() {
		// Serve returns ErrServerClosed on Close, which is the ordinary end of
		// a lease and not worth a line.
		if err := l.srv.Serve(limit(end.Proxy, leaseConns)); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			l.log.Warn("egress broker stopped serving", "for", f.Name, "lease", f.ID, "err", err)
		}
	})
	l.log.Info("egress broker open", "for", f.Name, "lease", f.ID, "hosts", len(policy.Targets()))
	return l, nil
}

func (b *Broker) logger() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}

// dialer returns the upstream dialer. The default is the guarded one a
// persona's own fetches use: the list of hosts and the guard together decide
// where a call may go, for a container as for the daemon itself. Without the
// guard the broker would dial, from outside the container's isolation, a
// name that resolves to the router or to the machine itself.
func (b *Broker) dialer() func(context.Context, string, string) (net.Conn, error) {
	if b.DialContext != nil {
		return b.DialContext
	}
	return guard.Dial(nil)
}

// socketName mints the 8 hex characters a lease's socket is named by. Random
// rather than sequential: the path budget wants it short, and unpredictability
// is free defence in depth behind the 0700 directory.
func socketName() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("mint broker socket name: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// Lease is one container's reach: a socket, and the grant that socket
// authorises against. Close ends both.
type Lease struct {
	holder Holder
	policy Policy
	end    *Endpoint
	srv    *http.Server
	log    *slog.Logger
	dial   func(context.Context, string, string) (net.Conn, error)
	roots  *x509.CertPool
	wg     sync.WaitGroup
	// open is what the lease holds for hosts it has a login for.
	open opened
	// agent is what it holds for the SSH keys it signs with.
	agent agentState

	mu sync.Mutex
	// tunnels is each live connection and the host it was opened to, so a
	// host taken off the list loses what is already flowing to it.
	tunnels map[net.Conn]string
	closed  bool
}

// Socket is the host path of this lease's endpoint — what internal/cell
// bind-mounts into the forwarder container. It is not a secret (holding the path grants nothing;
// holding the *socket* does), so it is safe to log.
func (l *Lease) Socket() string { return l.end.Socket }

// Alive reports whether the lease's sockets are still there for a container
// to find. They go with the lease, and before it when they were made by
// another process and that has ended.
func (l *Lease) Alive() bool {
	select {
	case <-l.end.Gone:
		return false
	default:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed
}

// Targets is what this lease permits, for the journal and for tests.
func (l *Lease) Targets() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.policy.Targets()
}

// Set replaces what the lease permits. A host added is reachable by the
// next connection, with nothing restarted in the container. A host removed
// is refused from then on, and a connection already open to it is cut: a
// host taken back is not reachable for as long as a download happens to
// last.
func (l *Lease) Set(hosts []string) {
	policy := NewPolicy(hosts)
	l.mu.Lock()
	if slices.Equal(policy.Targets(), l.policy.Targets()) {
		l.mu.Unlock()
		return
	}
	l.policy = policy
	var cut []net.Conn
	for c, target := range l.tunnels {
		if !policy.Permits(target) {
			cut = append(cut, c)
		}
	}
	l.mu.Unlock()
	for _, c := range cut {
		c.Close()
	}
	l.log.Info("egress broker changed", "for", l.holder.Name, "lease", l.holder.ID, "hosts", len(policy.Targets()))
}

func (l *Lease) permits(target string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.policy.Permits(target)
}

// refused tells the holder what was asked for and not given. The target is
// the container's own writing: the authority of its request, or the name in
// its hello. The holder puts it in sentences the box says in its own voice,
// to a persona and to a person, so only what reads as a host and nothing
// else is passed on. The rest is refused all the same and nobody is told a
// name.
func (l *Lease) refused(target string, why Refusal) {
	if l.holder.Refused != nil && plainTarget(target) {
		l.holder.Refused(target, why)
	}
}

// plainTarget reports whether a normalised target is written only in what a
// name, an address and a port are written in, and is no longer than a name
// can be. A name the DNS would not carry is one no person could approve.
func plainTarget(target string) bool {
	host, _, err := net.SplitHostPort(target)
	if err != nil || host == "" || len(host) > 253 {
		return false
	}
	return strings.TrimLeft(host, "abcdefghijklmnopqrstuvwxyz0123456789-._:") == ""
}

// serve handles one proxied request. Only CONNECT is answered.
//
// Plain-HTTP forward proxying — the absolute-URI `GET http://host/path` form —
// is refused, and the refusal is named rather than silent. Two reasons, and the
// first is the security one: an allowlist written in names is only meaningful
// if the connection is end-to-end encrypted to the name that was allowed.
// Forwarding cleartext would put the daemon in the middle of the box's traffic
// as a content-visible, content-modifiable hop, which is a larger claim than
// "the box may reach this host". The second is that nothing needs it: the
// one case where the broker does read a container's traffic is a host its
// person gave a login for, and that is TLS on both sides (open.go).
func (l *Lease) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		l.refuse(w, r.Host, http.StatusMethodNotAllowed,
			"the broker tunnels CONNECT only; a plain-HTTP proxied request is refused (use https)",
			"method", r.Method)
		return
	}
	target := r.Host // for CONNECT this is the authority, host:port
	norm, err := Normalize(target)
	if err != nil {
		l.refuse(w, target, http.StatusBadRequest, "malformed CONNECT target")
		return
	}
	if !l.permits(norm) {
		l.refused(norm, Ungiven)
		// The refusal names what was attempted and what was open, so an
		// operator reading the journal can see what a task tried to reach.
		// A host:port is a name, never a value.
		l.refuse(w, norm, http.StatusForbidden, "this host is not one the container was given")
		return
	}

	if g, ok := l.login(norm); ok {
		l.serveOpened(w, norm, g)
		return
	}

	upstream, err := l.dial(r.Context(), "tcp", norm)
	if err != nil {
		var denied *netsec.DeniedError
		if errors.As(err, &denied) {
			l.refused(norm, Home)
			l.refuse(w, norm, http.StatusForbidden, "this host is on the home network or this machine, which no approval opens")
			return
		}
		l.refuse(w, norm, http.StatusBadGateway, "upstream dial failed")
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		l.refuse(w, norm, http.StatusInternalServerError, "connection cannot be hijacked")
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		l.log.Warn("egress refused", "for", l.holder.Name, "lease", l.holder.ID, "reason", "hijack failed", "err", err)
		return
	}

	// Past this point the response is written by hand: the connection is no
	// longer the http package's to frame.
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		upstream.Close()
		client.Close()
		return
	}
	l.log.Info("egress allowed", "for", l.holder.Name, "lease", l.holder.ID)

	// Track both ends so Close can tear a live tunnel down: a container's
	// reach must end when its lease does.
	if !l.track(norm, client, upstream) {
		upstream.Close()
		client.Close()
		return
	}
	defer l.untrack(client, upstream)

	// The http package may have read past the CONNECT line already, so the
	// container's side is read through what it read with, or the first
	// bytes of the tunnel are dropped.
	var wg sync.WaitGroup
	wg.Go(func() {
		host, port, _ := net.SplitHostPort(norm)
		name, start, err := helloName(buf.Reader)
		if err == nil && name != "" && name != host {
			err = errors.New("the connection named a host other than the one it was opened to")
			if other, bad := Normalize(net.JoinHostPort(name, port)); bad == nil {
				l.refused(other, Ungiven)
			}
		}
		if err != nil {
			l.log.Warn("egress refused", "for", l.holder.Name, "lease", l.holder.ID, "reason", err.Error())
			upstream.Close()
			client.Close()
			return
		}
		if _, err := upstream.Write(start); err == nil {
			_, _ = io.Copy(upstream, buf.Reader)
		}
		halfClose(upstream)
	})
	wg.Go(func() {
		_, _ = io.Copy(client, upstream)
		halfClose(client)
	})
	wg.Wait()
	upstream.Close()
	client.Close()
}

// refuse writes the status and records the refusal. Every path that
// declines a connection goes through here.
//
// The log line carries the reason and not the host. What a person's
// container reaches is theirs, and the log is read by whoever operates the
// box; the host goes to the lease's holder instead, through Refused, and to
// the container in the answer.
func (l *Lease) refuse(w http.ResponseWriter, target string, status int, reason string, extra ...any) {
	args := []any{"for", l.holder.Name, "lease", l.holder.ID, "reason", reason}
	l.log.Warn("egress refused", append(args, extra...)...)
	http.Error(w, "fintan egress broker: "+reason+" ("+target+")", status)
}

// track records a tunnel's two ends. It refuses one whose lease has closed,
// or whose host was taken off the list between the check and here.
func (l *Lease) track(target string, conns ...net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || !l.policy.Permits(target) {
		return false
	}
	if l.tunnels == nil {
		l.tunnels = make(map[net.Conn]string)
	}
	for _, c := range conns {
		l.tunnels[c] = target
	}
	return true
}

func (l *Lease) untrack(conns ...net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range conns {
		delete(l.tunnels, c)
	}
}

// halfClose shuts down the write side so the peer sees EOF while the other
// direction keeps flowing. Falls back to a full close for a conn that cannot
// (the test fakes, mostly).
func halfClose(c net.Conn) {
	type closeWriter interface{ CloseWrite() error }
	if cw, ok := c.(closeWriter); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}

// Close revokes the container's reach: the socket stops accepting, every live
// tunnel is torn down, and the socket file is removed. This is the whole of revocation
// — there is no token to expire and nothing to remember to check, which is the
// property a socket was chosen for. Close is idempotent.
func (l *Lease) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	live := make([]net.Conn, 0, len(l.tunnels))
	for c := range l.tunnels {
		live = append(live, c)
	}
	l.tunnels = nil
	l.mu.Unlock()

	// Stop accepting first, then cut what is already flowing. An established
	// tunnel is not drained: the grant that authorised it has ended.
	err := l.srv.Close()
	for _, c := range live {
		c.Close()
	}
	l.open.mu.Lock()
	for _, t := range l.open.reaches {
		t.CloseIdleConnections()
	}
	l.open.logins, l.open.reaches = nil, nil
	l.open.mu.Unlock()
	l.agent.close()
	l.wg.Wait()
	l.end.Close()
	l.log.Info("egress broker closed", "for", l.holder.Name, "lease", l.holder.ID)
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}
