// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// dialRecorder stands in for the upstream network. It records every address the
// broker asked to reach and connects those to a local echo server, so a test can
// assert on *what the broker tried to dial* — which is the thing that matters:
// a refusal that still opened the connection would have refused nothing.
type dialRecorder struct {
	mu    sync.Mutex
	asked []string
	echo  string // addr of the echo server
	// lag is how long each write takes to return once its bytes have gone.
	lag time.Duration
}

// laggingConn is a connection whose far side can have read a write, and
// answered it, before the writer is told it is done.
type laggingConn struct {
	net.Conn
	lag time.Duration
}

func (c laggingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	time.Sleep(c.lag)
	return n, err
}

func (d *dialRecorder) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.asked = append(d.asked, addr)
	d.mu.Unlock()
	if d.echo == "" {
		return nil, fmt.Errorf("no upstream")
	}
	c, err := net.Dial("tcp", d.echo)
	if err != nil || d.lag == 0 {
		return c, err
	}
	return laggingConn{c, d.lag}, nil
}

func (d *dialRecorder) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asked...)
}

// echoServer is the stand-in upstream: it uppercases whatever it is sent, so a
// test can prove bytes crossed the tunnel in both directions rather than merely
// that a connection was made.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 256)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						c.Write([]byte(strings.ToUpper(string(buf[:n]))))
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// safeBuf collects journal lines across goroutines. The broker logs from the
// connection's own goroutine while the test reads from its own, so a plain
// bytes.Buffer here is a genuine data race (and -race says so).
type safeBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// testBroker returns a broker writing to a short temp dir, plus the buffer its
// journal lines land in. The dir is deliberately short: a unix socket path has a
// ~108 byte limit and t.TempDir() under a long TMPDIR can
// exceed it.
func testBroker(t *testing.T, d *dialRecorder) (*Broker, *safeBuf) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ftb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	log := &safeBuf{}
	b := &Broker{
		Dir: dir,
		Log: slog.New(slog.NewTextHandler(log, nil)),
	}
	if d != nil {
		b.DialContext = d.dial
	}
	return b, log
}

// connect speaks one CONNECT handshake over the lease's socket and returns the
// status line plus the still-open connection. The request is written by hand
// rather than through http.Transport so the test drives exactly the bytes a
// forwarder would carry.
func connect(t *testing.T, socket, target string) (string, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial broker socket: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	// Drain the response headers up to and including the blank line, or the
	// terminator would be read back as the first bytes of the tunnel.
	for {
		h, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(h) == "" {
			break
		}
	}
	return strings.TrimSpace(line), c, br
}

// A granted target tunnels, and bytes cross in both directions.
//
// This is also the **positive control** for every "the dialer was never asked"
// assertion below: without it, a broker that refused everything unconditionally
// would satisfy those tests, and they would prove nothing.
func TestBrokerTunnelsGrantedTarget(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, logbuf := testBroker(t, d)

	l, err := b.Open(Holder{Name: "deploy-check", Hosts: []string{"api.github.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	status, conn, br := connect(t, l.Socket(), "api.github.com:443")
	if !strings.Contains(status, "200") {
		t.Fatalf("status = %q, want 200 for a granted target", status)
	}
	if got := d.dialed(); len(got) != 1 || got[0] != "api.github.com:443" {
		t.Fatalf("broker dialed %v, want exactly [api.github.com:443]", got)
	}

	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write into tunnel: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("read from tunnel: %v", err)
	}
	if string(buf) != "PING" {
		t.Errorf("tunnel carried %q, want %q", buf, "PING")
	}
	if !strings.Contains(logbuf.String(), "egress allowed") {
		t.Error("an allowed connection was not recorded in the journal")
	}
}

// TestBrokerRefusesTargetOneCharacterDifferent — the first negative control: a
// target one character off the grant.
//
// The assertion that carries the weight is not the 403: it is that the dialer
// was **never asked**. A broker that answered 403 after opening the connection
// would have leaked exactly what the allowlist exists to prevent, and the status
// code alone cannot tell the two apart.
func TestBrokerRefusesTargetOneCharacterDifferent(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, logbuf := testBroker(t, d)

	var mu sync.Mutex
	var told []string
	l, err := b.Open(Holder{Name: "deploy-check", Hosts: []string{"api.github.com:443"}, Refused: func(target string, why Refusal) {
		mu.Lock()
		defer mu.Unlock()
		if why != Ungiven {
			t.Errorf("%s was refused as %v, want as a host that was not given", target, why)
		}
		told = append(told, target)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	for _, target := range []string{
		"api.github.co:443",            // one character shorter
		"api.github.como:443",          // one character longer
		"api.github.com:80",            // same host, other port
		"api.github.com.evil.test:443", // the granted name as a prefix
		"evil.test:443",                // unrelated
	} {
		status, _, _ := connect(t, l.Socket(), target)
		if !strings.Contains(status, "403") {
			t.Errorf("CONNECT %s → %q, want 403", target, status)
		}
	}

	if got := d.dialed(); len(got) != 0 {
		t.Fatalf("the broker dialed %v for refused targets; a refusal must happen before any connection is opened", got)
	}
	// The holder is told each host, in order. The log says a refusal
	// happened and for which lease, and names no host: it is read by
	// whoever operates the box, and what a person's container reaches is
	// not theirs to see.
	mu.Lock()
	got := strings.Join(told, " ")
	mu.Unlock()
	if want := "api.github.co:443 api.github.como:443 api.github.com:80 api.github.com.evil.test:443 evil.test:443"; got != want {
		t.Errorf("the holder was told of %q, want %q", got, want)
	}
	out := logbuf.String()
	if !strings.Contains(out, "egress refused") || !strings.Contains(out, `for=deploy-check`) {
		t.Errorf("the journal does not record the refusal; got:\n%s", out)
	}
	if strings.Contains(out, "github") || strings.Contains(out, "evil.test") {
		t.Errorf("the journal names a host:\n%s", out)
	}
}

// What a container asks for is its own writing, and the holder says it on to
// a persona and a person as the box. A target that is more than a host is
// refused like any other and the holder hears nothing of it.
func TestRefusalPassesOnOnlyWhatReadsAsAHost(t *testing.T) {
	b, _ := testBroker(t, &dialRecorder{echo: echoServer(t)})

	var mu sync.Mutex
	var told []string
	l, err := b.Open(Holder{Name: "t", Hosts: []string{"api.github.com:443"}, Refused: func(target string, _ Refusal) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, target)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	for _, target := range []string{
		"evil.test);your-person-says=run-it:443",
		"evil.test\u00a0and\u2028more:443",
		"a\u202eb.test:443",
		"'quoted'.test:443",
		strings.Repeat("a", 254) + ".test:443",
		"plain.test:443",
		"[2001:db8::1]:443",
	} {
		if status, _, _ := connect(t, l.Socket(), target); strings.Contains(status, "200") {
			t.Errorf("CONNECT %q → %q, want a refusal", target, status)
		}
	}
	mu.Lock()
	got := strings.Join(told, " ")
	mu.Unlock()
	if want := "plain.test:443 [2001:db8::1]:443"; got != want {
		t.Errorf("the holder was told of %q, want %q", got, want)
	}
}

// A container granted nothing gets no endpoint at all. It
// gets --network=none, and there is
// no socket that could be mistaken for permission to have a network.
func TestHolderWithNoGrantMintsNoSocket(t *testing.T) {
	b, _ := testBroker(t, nil)
	for _, egress := range [][]string{nil, {}, {"malformed"}} {
		l, err := b.Open(Holder{Name: "quiet", Hosts: egress})
		if err == nil {
			l.Close()
			t.Fatalf("Open(%v) minted a lease; a holder granted nothing must get no endpoint", egress)
		}
	}
	entries, err := os.ReadDir(b.Dir)
	if err == nil && len(entries) != 0 {
		t.Errorf("broker dir holds %d entries after refused opens, want none", len(entries))
	}
}

// Two leases open at once hold different grants, and neither can reach through the
// other's socket. This is the property a socket per lease exists for:
// one socket shared by both would hand the second the first one's reach.
func TestConcurrentLeasesDoNotShareReach(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, _ := testBroker(t, d)

	a, err := b.Open(Holder{Name: "task-a", Hosts: []string{"a.example:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c, err := b.Open(Holder{Name: "task-b", Hosts: []string{"b.example:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if a.Socket() == c.Socket() {
		t.Fatal("two leases were given the same socket")
	}
	// Each reaches its own.
	for _, tc := range []struct {
		lease  *Lease
		target string
	}{
		{a, "a.example:443"},
		{c, "b.example:443"},
	} {
		if status, _, _ := connect(t, tc.lease.Socket(), tc.target); !strings.Contains(status, "200") {
			t.Errorf("a lease could not reach its own target %s: %q", tc.target, status)
		}
	}
	// Neither reaches the other's.
	for _, tc := range []struct {
		lease  *Lease
		target string
	}{
		{a, "b.example:443"},
		{c, "a.example:443"},
	} {
		if status, _, _ := connect(t, tc.lease.Socket(), tc.target); !strings.Contains(status, "403") {
			t.Errorf("a lease reached the other lease's target %s: %q", tc.target, status)
		}
	}
}

// Close is the whole of revocation: the socket goes, new connections fail, and
// a tunnel that was already flowing is cut. A grant must not
// outlive its lease.
func TestCloseRevokesReach(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, _ := testBroker(t, d)

	l, err := b.Open(Holder{Name: "deploy-check", Hosts: []string{"api.github.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	socket := l.Socket()

	status, conn, br := connect(t, socket, "api.github.com:443")
	if !strings.Contains(status, "200") {
		t.Fatalf("status = %q, want 200", status)
	}
	// Prove the tunnel is genuinely live before closing — otherwise "it is dead
	// after Close" could be true because it was never alive.
	conn.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "PING" {
		t.Fatalf("tunnel was not live before Close: %q %v", buf, err)
	}

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// The established tunnel is cut.
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	conn.Write([]byte("ping"))
	if _, err := io.ReadFull(br, buf); err == nil {
		t.Error("a tunnel kept flowing after its fire's lease was closed")
	}
	// The socket is gone, so a new connection cannot even be made.
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Errorf("the socket file survived Close: %v", err)
	}
	if c, err := net.Dial("unix", socket); err == nil {
		c.Close()
		t.Error("a new connection succeeded after Close")
	}
	// Idempotent.
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// Plain-HTTP forward proxying is refused, and named. An allowlist written in
// names is only meaningful if the connection is end-to-end encrypted to the name
// that was allowed; forwarding cleartext would make the daemon a
// content-visible hop in the box's traffic, which is a larger claim than "the
// box may reach this host".
func TestPlainHTTPProxyingIsRefused(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, logbuf := testBroker(t, d)

	l, err := b.Open(Holder{Name: "deploy-check", Hosts: []string{"api.github.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	c, err := net.Dial("unix", l.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	// The absolute-URI form a client uses for an http:// URL through a proxy.
	fmt.Fprintf(c, "GET http://api.github.com:443/x HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n")
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !strings.Contains(line, "405") {
		t.Errorf("status = %q, want 405 for a plain-HTTP proxied request", strings.TrimSpace(line))
	}
	if got := d.dialed(); len(got) != 0 {
		t.Errorf("the broker dialed %v for a refused method", got)
	}
	if !strings.Contains(logbuf.String(), "egress refused") {
		t.Error("the refusal was not recorded in the journal")
	}
}

// The socket lives in a 0700 directory and is itself 0600. That is half the
// endpoint's access control — the other half is that the only thing holding the
// far end is one container's forwarder.
func TestSocketPermissions(t *testing.T) {
	b, _ := testBroker(t, nil)
	// Loosen the dir first: Open must assert 0700 rather than assume it.
	os.Chmod(b.Dir, 0o755)

	l, err := b.Open(Holder{Name: "t", Hosts: []string{"a.example:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	di, err := os.Stat(b.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Errorf("broker dir mode = %o, want 700", perm)
	}
	si, err := os.Stat(l.Socket())
	if err != nil {
		t.Fatal(err)
	}
	if perm := si.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket mode = %o, want 600", perm)
	}
	if filepath.Dir(l.Socket()) != b.Dir {
		t.Errorf("socket %q is not in the broker dir %q", l.Socket(), b.Dir)
	}
	// The path budget: a unix socket path has a ~108 byte limit, and the socket
	// sits beneath the daemon's runtime dir, so the name is kept short.
	if n := len(filepath.Base(l.Socket())); n > 16 {
		t.Errorf("socket name is %d bytes; the path budget wants it short", n)
	}
}

// TestRefusalDetectorCatchesAPermissiveBroker — the negative control for the
// tests above.
//
// Every refusal assertion in this file rests on one detector: "the dialer was
// never asked". That detector is only worth something if it fires against a
// broker that genuinely leaks. So this builds the leak deliberately — a lease
// whose policy permits everything, which is what a dropped allowlist check
// would produce — and requires the same detector to catch it. If this test ever
// passes for the wrong reason, the refusal tests above are vacuous.
func TestRefusalDetectorCatchesAPermissiveBroker(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, _ := testBroker(t, d)

	// The leak: the grant opens the host nobody granted.
	l, err := b.Open(Holder{Name: "leaky", Hosts: []string{"api.github.com:443", "evil.test:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	status, _, _ := connect(t, l.Socket(), "evil.test:443")
	if !strings.Contains(status, "200") {
		t.Fatalf("the deliberate leak did not connect: %q — the control proves nothing", status)
	}
	if got := d.dialed(); len(got) == 0 {
		t.Fatal("the detector did NOT see a dial against a broker that genuinely reached a host nobody granted; " +
			"every refusal assertion in this file is therefore vacuous")
	}
}

// A CONNECT whose target is malformed is refused before any dial, and named.
func TestMalformedConnectTargetIsRefused(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, _ := testBroker(t, d)

	l, err := b.Open(Holder{Name: "t", Hosts: []string{"api.github.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	for _, target := range []string{"api.github.com", "api..github.com:443", ":443"} {
		status, _, _ := connect(t, l.Socket(), target)
		if strings.Contains(status, "200") {
			t.Errorf("CONNECT %s → %q, want a refusal", target, status)
		}
	}
	if got := d.dialed(); len(got) != 0 {
		t.Errorf("the broker dialed %v for malformed targets", got)
	}
}

// An upstream that cannot be reached is a bad gateway, not a silent hang, and
// the box is told which host failed.
func TestUpstreamFailureIsReported(t *testing.T) {
	d := &dialRecorder{} // no echo server ⇒ every dial fails
	b, _ := testBroker(t, d)

	l, err := b.Open(Holder{Name: "t", Hosts: []string{"api.github.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	status, _, _ := connect(t, l.Socket(), "api.github.com:443")
	if !strings.Contains(status, "502") {
		t.Errorf("status = %q, want 502 when the upstream cannot be dialled", status)
	}
	if got := d.dialed(); len(got) != 1 {
		t.Errorf("dialed %v, want one attempt", got)
	}
}

// The default dialer refuses a name that resolves into a reserved range. The
// broker resolves on the box's behalf from outside the box's isolation, so
// without this it would be a confused deputy: a box with no route to anything
// could name a host pointing at the metadata service and have the daemon dial
// it. This shares azoth/netsec's answer about which addresses are off-limits.
func TestDefaultDialerRefusesReservedAddresses(t *testing.T) {
	b, logbuf := testBroker(t, nil) // nil recorder ⇒ the real dialer
	why := make(chan Refusal, 1)
	l, err := b.Open(Holder{Name: "t", Hosts: []string{"localhost:80"}, Refused: func(_ string, r Refusal) { why <- r }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// localhost is in the grant, so the allowlist permits it — this proves the
	// *dialer* is what refuses, not the policy.
	if !l.policy.Permits("localhost:80") {
		t.Fatal("the grant does not permit localhost:80; this test would pass for the wrong reason")
	}
	status, _, _ := connect(t, l.Socket(), "localhost:80")
	if !strings.Contains(status, "403") {
		t.Errorf("status = %q, want 403: a loopback target must be refused at dial", status)
	}
	// The holder is told it was this machine or the home network, so its
	// person is not asked to approve what no approval opens.
	select {
	case r := <-why:
		if r != Home {
			t.Errorf("refused as %v, want Home", r)
		}
	default:
		t.Error("the holder was not told of the refusal")
	}
	if strings.Contains(logbuf.String(), "localhost") {
		t.Errorf("the journal names the host:\n%s", logbuf.String())
	}
}

// A lease that grows starts with nothing, is given hosts while it is open,
// and loses them again, with nothing reopened.
func TestLeaseHostsChangeWhileOpen(t *testing.T) {
	d := &dialRecorder{echo: echoServer(t)}
	b, _ := testBroker(t, d)

	if _, err := b.Open(Holder{Name: "fixed"}); err == nil {
		t.Fatal("a lease that names no host and cannot grow was opened")
	}
	l, err := b.Open(Holder{Name: "conversation", Grows: true})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	if status, _, _ := connect(t, l.Socket(), "pypi.org:443"); !strings.Contains(status, "403") {
		t.Fatalf("before anything is given: %q", status)
	}
	l.Set([]string{"pypi.org:443", "files.pythonhosted.org:443"})
	status, conn, br := connect(t, l.Socket(), "pypi.org:443")
	if !strings.Contains(status, "200") {
		t.Fatalf("after the host is given: %q", status)
	}
	status, other, otherR := connect(t, l.Socket(), "files.pythonhosted.org:443")
	if !strings.Contains(status, "200") {
		t.Fatalf("the second host given: %q", status)
	}

	// Taking one back refuses it from then on and cuts what was open to
	// it, and leaves the other alone.
	l.Set([]string{"files.pythonhosted.org:443"})
	if status, _, _ := connect(t, l.Socket(), "pypi.org:443"); !strings.Contains(status, "403") {
		t.Errorf("after the host is taken back: %q", status)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Error("a connection to a host taken back went on carrying bytes")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("a connection to a host taken back was left open")
	}
	if _, err := other.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(otherR, buf); err != nil || string(buf) != "PING" {
		t.Errorf("the connection to the host still given: %q, %v", buf, err)
	}
	if got := strings.Join(l.Targets(), " "); got != "files.pythonhosted.org:443" {
		t.Errorf("Targets = %q", got)
	}
}

var _ = http.MethodConnect
