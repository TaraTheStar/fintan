// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"

	"github.com/TaraTheStar/azoth/netsec"
	"golang.org/x/net/http/httpguts"
)

// A login is a credential the broker presents to one host on a container's
// behalf, so that the container signs in without ever holding it.
//
// Everywhere else the broker carries TLS it cannot read, and that stays the
// rule: the list of hosts means something because a connection is encrypted
// end to end to the name that was allowed. A host with a login is an
// exception (the other is asked.go), and it is its person's own choice for
// that host: the broker
// answers the container's TLS itself, with a certificate from an authority
// made for this lease that only this container trusts, and makes the real
// connection outward with the login added. The container's code can use the
// login for as long as the lease lasts and cannot read it or take it away.
//
// The cost is stated where the choice is made: for that one host the daemon
// reads what the container sends and receives.
type Login struct {
	// Name is what the secret is called, for the journal. A name is not a
	// value.
	Name string
	// Header is the header the login is sent in, and Value what it is set
	// to. Value is asked for each request and never kept: a secret locked
	// or removed in the middle of a conversation stops working at the next
	// request. Whatever the container sent under the same header is
	// replaced.
	Header string
	Value  func() (string, error)
	// Certificate, when set, is presented to the host as the client's.
	Certificate func() (*tls.Certificate, error)
}

func (g Login) valid() error {
	if g.Header == "" && g.Certificate == nil {
		return errors.New("a login adds a header or presents a certificate")
	}
	if g.Header != "" {
		if !httpguts.ValidHeaderFieldName(g.Header) {
			return fmt.Errorf("%q is not a header's name", g.Header)
		}
		if g.Value == nil {
			return errors.New("a login that adds a header needs its value")
		}
	}
	return nil
}

// opened is what a lease holds once it has a login: the authority it
// answers TLS with, and the transports it reaches the real hosts through.
type opened struct {
	mu     sync.Mutex
	logins map[string]Login // by host:port
	// The authority is made the first time it is asked for and lives in
	// memory only. Its key signs for any name, so it is never written
	// down, and it is trusted by one container.
	caKey   *ecdsa.PrivateKey
	caCert  *x509.Certificate
	caPEM   []byte
	leaves  map[string]*tls.Certificate
	reaches map[string]*http.Transport
}

// SetLogins replaces the logins a lease uses, each for one host:port. A
// host with a login has to be one the lease permits as well; a login for a
// host that is not is simply never used. A login taken away stops at once:
// what is open to its host is cut.
func (l *Lease) SetLogins(logins map[string]Login) error {
	next := make(map[string]Login, len(logins))
	for target, g := range logins {
		norm, err := Normalize(target)
		if err != nil {
			return err
		}
		if err := g.valid(); err != nil {
			return fmt.Errorf("the login %s: %w", g.Name, err)
		}
		next[norm] = g
	}
	l.open.mu.Lock()
	var gone []string
	for target, old := range l.open.logins {
		if now, ok := next[target]; !ok || now.Name != old.Name || now.Header != old.Header {
			gone = append(gone, target)
		}
	}
	l.open.logins = next
	var idle []*http.Transport
	for _, target := range gone {
		if t := l.open.reaches[target]; t != nil {
			idle = append(idle, t)
			delete(l.open.reaches, target)
		}
	}
	l.open.mu.Unlock()
	for _, t := range idle {
		t.CloseIdleConnections()
	}
	if len(gone) > 0 {
		l.cut(func(target string) bool {
			for _, g := range gone {
				if g == target {
					return true
				}
			}
			return false
		})
	}
	return nil
}

// cut closes every tracked connection to a host that match picks.
func (l *Lease) cut(match func(target string) bool) {
	l.mu.Lock()
	var cut []net.Conn
	for c, target := range l.tunnels {
		if match(target) {
			cut = append(cut, c)
		}
	}
	l.mu.Unlock()
	for _, c := range cut {
		c.Close()
	}
}

func (l *Lease) login(target string) (Login, bool) {
	l.open.mu.Lock()
	defer l.open.mu.Unlock()
	g, ok := l.open.logins[target]
	return g, ok
}

// Authority is the certificate of this lease's own authority, in PEM. A
// container that is to use a login has to trust it, and nothing else ever
// should: it is made for one lease and dies with it.
func (l *Lease) Authority() ([]byte, error) {
	l.open.mu.Lock()
	defer l.open.mu.Unlock()
	if err := l.open.authority(); err != nil {
		return nil, err
	}
	return l.open.caPEM, nil
}

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func (o *opened) authority() error {
	if o.caCert != nil {
		return nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	n, err := serial()
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          n,
		Subject:               pkix.Name{CommonName: "fintan, for one container"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	o.caKey, o.caCert = key, cert
	o.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return nil
}

// leafLife is how long a certificate the broker answers with is good for.
// One that has run out is made again, so it bounds nothing but how stale a
// copy can be.
const leafLife = 30 * 24 * time.Hour

// leaf is the certificate the broker answers a host's name with.
func (o *opened) leaf(host string) (*tls.Certificate, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.leaves[host]; c != nil && time.Now().Before(c.Leaf.NotAfter.Add(-time.Hour)) {
		return c, nil
	}
	if err := o.authority(); err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	n, err := serial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: n,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(leafLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, o.caCert, &key.PublicKey, o.caKey)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}
	if o.leaves == nil {
		o.leaves = map[string]*tls.Certificate{}
	}
	o.leaves[host] = c
	return c, nil
}

// reach is the transport one host with a login is reached through. It
// dials the way a tunnel does, through the guard, and checks the host's own
// certificate as any client would: opening the container's side of the
// connection is no reason to trust the far side less.
func (l *Lease) reach(target string, g Login) *http.Transport {
	l.open.mu.Lock()
	defer l.open.mu.Unlock()
	if t := l.open.reaches[target]; t != nil {
		return t
	}
	t := l.transport(target, g)
	if l.open.reaches == nil {
		l.open.reaches = map[string]*http.Transport{}
	}
	l.open.reaches[target] = t
	return t
}

// transport makes what reach keeps. The zero Login adds nothing.
func (l *Lease) transport(target string, g Login) *http.Transport {
	host, _, _ := net.SplitHostPort(target)
	cfg := &tls.Config{ServerName: host, RootCAs: l.roots, MinVersion: tls.VersionTLS12}
	if g.Certificate != nil {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return g.Certificate() }
	}
	return &http.Transport{
		// Whatever address the request names, the connection goes to the
		// host that was checked.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			c, err := l.dial(ctx, "tcp", target)
			if err != nil {
				return nil, err
			}
			tc := &trackedConn{Conn: c, lease: l}
			if !l.track(target, tc) {
				c.Close()
				return nil, errors.New("the lease has closed, or this host was taken back")
			}
			return tc, nil
		},
		TLSClientConfig:       cfg,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   handshakeTimeout,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       90 * time.Second,
		Proxy:                 nil,
	}
}

// trackedConn is a connection to a host with a login. The lease knows of
// it for as long as it is open, so that closing the lease, or taking the
// host or the login back, cuts it.
type trackedConn struct {
	net.Conn
	lease *Lease
	once  sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { c.lease.untrack(c) })
	return c.Conn.Close()
}

// serveOpened answers a CONNECT to a host with a login. The container is
// told the tunnel is up, as for any host, and what it then speaks TLS to is
// the broker.
func (l *Lease) serveOpened(w http.ResponseWriter, target string, g Login) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		l.refuse(w, target, http.StatusInternalServerError, "connection cannot be hijacked")
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		l.log.Warn("egress refused", "for", l.holder.Name, "lease", l.holder.ID, "reason", "hijack failed", "err", err)
		return
	}
	defer client.Close()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	if !l.track(target, client) {
		return
	}
	defer l.untrack(client)
	// The name of the login is logged and the host is not, as for a tunnel.
	l.log.Info("egress allowed", "for", l.holder.Name, "lease", l.holder.ID, "login", g.Name)

	host, _, _ := net.SplitHostPort(target)
	inner := tls.Server(&buffered{Conn: client, r: buf.Reader}, &tls.Config{
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return l.open.leaf(host) },
		// One protocol on this side keeps what is read here simple. The
		// far side speaks whatever the host offers.
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
	})
	defer inner.Close()
	client.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := inner.Handshake(); err != nil {
		// A container that does not trust the authority ends here. It is
		// told nothing more: the failure is its own TLS library's to
		// report.
		l.log.Info("egress login unused", "for", l.holder.Name, "lease", l.holder.ID, "login", g.Name, "reason", "the container did not accept the broker's certificate")
		return
	}
	client.SetDeadline(time.Time{})

	srv := &http.Server{Handler: l.carry(target, g, l.reach(target, g)), ReadHeaderTimeout: handshakeTimeout, MaxHeaderBytes: requestHeader, ErrorLog: nil}
	// Serving ends when the connection is closed, by whoever closes it. A
	// request that asks to become something else, a websocket, is handed
	// over by the server to the proxy, which carries it both ways and closes
	// it when either side is done. To the server that connection is finished
	// the moment it is handed over, and ending there would close it under
	// the proxy before a byte had crossed.
	one := &oneConn{done: make(chan struct{})}
	one.conn = &closing{Conn: inner, closed: one.finish}
	_ = srv.Serve(one)
}

// carry sends the requests it is handed on to target over t, with the login
// g added. The zero Login adds nothing.
func (l *Lease) carry(target string, g Login, t *http.Transport) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "https", target
			// The name in the request is the container's to write, and a
			// front end that serves many sites hands the request, and
			// the login in it, to the one it names.
			pr.Out.Host = strings.TrimSuffix(target, ":443")
			// Added last: a request can list headers for a proxy to drop,
			// and this one is not the container's to drop.
			if g.Header != "" {
				value, _ := pr.In.Context().Value(loginKey{}).(string)
				pr.Out.Header.Set(g.Header, value)
			}
		},
		Transport:     t,
		FlushInterval: -1,
		ErrorLog:      nil,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var denied *netsec.DeniedError
			if errors.As(err, &denied) {
				l.refused(target, Home)
				http.Error(w, "this host is on the home network or this machine, which no approval opens", http.StatusForbidden)
				return
			}
			// The error can quote the request, which now carries the login.
			http.Error(w, "the host could not be reached", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Asked again each time: taken back, the login is gone by the next
		// request, and a request is never sent on without it.
		if now, _ := l.login(target); now.Name != g.Name {
			http.Error(w, "the login for this host was taken back", http.StatusForbidden)
			return
		}
		if g.Header != "" {
			value, err := g.Value()
			if err != nil || !httpguts.ValidHeaderFieldValue(value) {
				http.Error(w, "the login for this host cannot be opened now, so nothing was sent", http.StatusServiceUnavailable)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), loginKey{}, value))
		}
		// A certificate is presented when a connection opens, and one
		// connection carries many requests. Asking here too is what stops
		// the next request once it is locked.
		if g.Certificate != nil {
			if _, err := g.Certificate(); err != nil {
				http.Error(w, "the login for this host cannot be opened now, so nothing was sent", http.StatusServiceUnavailable)
				return
			}
		}
		// Left to itself the server closes a request's body when its answer
		// begins. The transport reads that body once more after its last
		// byte, and an answer that came first makes that read fail, which
		// closes the connection to the host with the answer half read.
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			http.Error(w, "the request could not be carried", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// closing is a connection that says when it has been closed.
type closing struct {
	net.Conn
	closed func()
}

func (c *closing) Close() error {
	defer c.closed()
	return c.Conn.Close()
}

// loginKey is where a request carries the value of its login, between its
// being opened and its being sent.
type loginKey struct{}

// buffered is a connection whose first bytes were already read into r.
type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.r.Read(p) }

// oneConn is a listener that hands out one connection and then waits until
// that connection is finished, so that an http.Server can serve exactly it.
type oneConn struct {
	conn net.Conn
	once sync.Once
	gave bool
	mu   sync.Mutex
	done chan struct{}
}

func (o *oneConn) Accept() (net.Conn, error) {
	o.mu.Lock()
	first := !o.gave
	o.gave = true
	o.mu.Unlock()
	if first {
		return o.conn, nil
	}
	<-o.done
	return nil, io.EOF
}

func (o *oneConn) finish()        { o.once.Do(func() { close(o.done) }) }
func (o *oneConn) Close() error   { o.finish(); return nil }
func (o *oneConn) Addr() net.Addr { return o.conn.LocalAddr() }
