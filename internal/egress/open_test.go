// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/netsec"
)

const loginValue = "Bearer ghp_quagga-login-value-0123456789"

// upstream is the real host: a TLS server that records what it was sent.
// httptest's certificate is good for example.com, which is what the tests
// call it.
type upstream struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []http.Header
	// certs is each client certificate presented.
	certs int
}

func newUpstream(t *testing.T, wantClientCert bool) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.seen = append(u.seen, r.Header.Clone())
		if r.TLS != nil {
			u.certs += len(r.TLS.PeerCertificates)
		}
		u.mu.Unlock()
		switch r.URL.Path {
		case "/elsewhere":
			http.Redirect(w, r, "https://other.example/landing", http.StatusFound)
		case "/switch":
			// What a websocket does first: the connection stops being
			// HTTP and both sides write as they please.
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer conn.Close()
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: lines\r\n\r\n")
			rw.Flush()
			for {
				line, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				fmt.Fprintf(rw, "said %s", line)
				rw.Flush()
			}
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "host=%s body=%s", r.Host, body)
		case "/slowly":
			// Answers in two parts, the second well after the first.
			body, _ := io.ReadAll(r.Body)
			w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			time.Sleep(200 * time.Millisecond)
			w.Write(body[len(body)/2:])
		default:
			fmt.Fprintf(w, "hello from %s", r.Host)
		}
	}))
	if wantClientCert {
		u.srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	}
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) headers() []http.Header {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]http.Header(nil), u.seen...)
}

func (u *upstream) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(u.srv.Certificate())
	return pool
}

// through makes an HTTPS client that goes through a lease's socket the way
// a container's would through its forwarder: a CONNECT, then TLS, trusting
// only roots.
func through(t *testing.T, socket string, roots *x509.CertPool) *http.Client {
	t.Helper()
	tr := &http.Transport{
		DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			c, err := net.Dial("unix", socket)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
			br := bufio.NewReader(c)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				c.Close()
				return nil, err
			}
			if resp.StatusCode != http.StatusOK {
				c.Close()
				return nil, fmt.Errorf("CONNECT answered %d", resp.StatusCode)
			}
			host, _, _ := net.SplitHostPort(addr)
			tc := tls.Client(c, &tls.Config{ServerName: host, RootCAs: roots})
			if err := tc.HandshakeContext(ctx); err != nil {
				c.Close()
				return nil, err
			}
			return tc, nil
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func authorityOf(t *testing.T, l *Lease) *x509.CertPool {
	t.Helper()
	pemBytes, err := l.Authority()
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		t.Fatal("the lease's authority is not a certificate")
	}
	return pool
}

func get(t *testing.T, c *http.Client, url string, headers ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func openWithLogin(t *testing.T, u *upstream, hosts []string) (*Lease, *dialRecorder, fmt.Stringer) {
	t.Helper()
	d := &dialRecorder{echo: u.srv.Listener.Addr().String()}
	b, log := testBroker(t, d)
	b.Roots = u.roots()
	l, err := b.Open(Holder{Name: "test", Hosts: hosts, Grows: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, d, log
}

// The host can answer before the broker is done with the request's body.
// What is left to do with it must not cut the answer short.
func TestBrokerCarriesAnAnswerThatOvertakesItsRequest(t *testing.T) {
	u := newUpstream(t, false)
	l, d, _ := openWithLogin(t, u, []string{"example.com:443"})
	d.lag = 20 * time.Millisecond
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH_LOGIN")}); err != nil {
		t.Fatal(err)
	}
	c := through(t, l.Socket(), authorityOf(t, l))
	const size = 200_000
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/slowly", strings.NewReader(strings.Repeat("x", size)))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || len(got) != size {
		t.Errorf("%d bytes of %d came back: %v", len(got), size, err)
	}
}

func bearer(name string) Login {
	return Login{Name: name, Header: "Authorization", Value: func() (string, error) { return loginValue, nil }}
}

// A host with a login is answered by the broker, which adds the login to
// what it sends on. The container's code never holds it: what it sent under
// that header is replaced, and nothing it receives carries it.
func TestBrokerAddsALoginTheContainerNeverHolds(t *testing.T) {
	u := newUpstream(t, false)
	l, d, log := openWithLogin(t, u, []string{"example.com:443", "other.example:443"})
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH_LOGIN")}); err != nil {
		t.Fatal(err)
	}
	c := through(t, l.Socket(), authorityOf(t, l))

	status, body := get(t, c, "https://example.com/", "Authorization", "Bearer what-the-container-made-up", "X-Mine", "kept")
	if status != http.StatusOK || body != "hello from example.com" {
		t.Fatalf("through the login: %d %q", status, body)
	}
	seen := u.headers()
	if len(seen) != 1 || seen[0].Get("Authorization") != loginValue {
		t.Fatalf("the host was sent %q", seen[0].Get("Authorization"))
	}
	if seen[0].Get("X-Mine") != "kept" {
		t.Error("the container's other headers were dropped")
	}
	if seen[0].Get("X-Forwarded-For") != "" || seen[0].Get("Via") != "" {
		t.Errorf("the broker told the host about itself: %v", seen[0])
	}
	// A body goes through whole, and several requests share the connection.
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/echo", strings.NewReader(strings.Repeat("x", 200_000)))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if len(got) != len("host=example.com body=")+200_000 {
		t.Errorf("a large body came back as %d bytes", len(got))
	}
	// A redirect to another host is handed back, not followed: the login
	// is for one host, and the broker sends it nowhere else.
	status, _ = get(t, c, "https://example.com/elsewhere")
	if status != http.StatusFound {
		t.Errorf("a redirect answered %d", status)
	}
	for _, asked := range d.dialed() {
		if asked != "example.com:443" {
			t.Errorf("the broker dialled %q for a login that is example.com's", asked)
		}
	}
	// Nothing printed carries the value or the host; the login's name is
	// there.
	if out := log.String(); strings.Contains(out, "ghp_quagga") || strings.Contains(out, "example.com") || !strings.Contains(out, "login=GH_LOGIN") {
		t.Errorf("the log: %s", out)
	}
}

// A request that becomes something other than HTTP, as a websocket does,
// goes on through a host with a login for as long as both sides keep it
// open, and carries the login like any other.
func TestAConnectionThatSwitchesProtocolsStaysOpen(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH_LOGIN")}); err != nil {
		t.Fatal(err)
	}
	c := through(t, l.Socket(), authorityOf(t, l))

	req, _ := http.NewRequest(http.MethodGet, "https://example.com/switch", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "lines")
	// By the transport itself: a client with a time limit hands the answer
	// back in something that can only be read.
	resp, err := c.Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("asking to switch answered %d", resp.StatusCode)
	}
	both, ok := resp.Body.(io.ReadWriter)
	if !ok {
		t.Fatal("the switched connection cannot be written to")
	}
	lines := bufio.NewReader(both)
	for _, word := range []string{"one", "two", "three"} {
		if _, err := fmt.Fprintf(both, "%s\n", word); err != nil {
			t.Fatalf("writing %q after the switch: %v", word, err)
		}
		got, err := lines.ReadString('\n')
		if err != nil || got != "said "+word+"\n" {
			t.Fatalf("after the switch %q came back as %q, %v", word, got, err)
		}
	}
	if seen := u.headers(); len(seen) != 1 || seen[0].Get("Authorization") != loginValue {
		t.Errorf("the switch was asked for without the login: %v", seen)
	}
}

// A host without a login is still a tunnel the broker cannot read: the
// container sees the host's own certificate and never the broker's.
func TestAHostWithoutALoginIsStillEndToEnd(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	// Trusting the host's own certificate works; trusting only the
	// broker's authority does not, since the broker is not in the middle.
	if status, _ := get(t, through(t, l.Socket(), u.roots()), "https://example.com/"); status != http.StatusOK {
		t.Fatalf("end to end: %d", status)
	}
	if got := u.headers(); got[0].Get("Authorization") != "" {
		t.Error("a login was added for a host that has none")
	}
	c := through(t, l.Socket(), authorityOf(t, l))
	if _, err := c.Get("https://example.com/"); err == nil {
		t.Error("the broker answered TLS for a host it has no login for")
	}
}

// The login is asked for at each request. One that cannot be opened sends
// nothing on, and one taken back stops at once.
func TestALoginThatCannotBeOpenedSendsNothing(t *testing.T) {
	u := newUpstream(t, false)
	l, _, log := openWithLogin(t, u, []string{"example.com:443"})
	var locked bool
	var mu sync.Mutex
	g := Login{Name: "GH_LOGIN", Header: "Authorization", Value: func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if locked {
			return "", errors.New("locked: " + loginValue)
		}
		return loginValue, nil
	}}
	l.SetLogins(map[string]Login{"example.com:443": g})
	c := through(t, l.Socket(), authorityOf(t, l))
	if status, _ := get(t, c, "https://example.com/"); status != http.StatusOK {
		t.Fatal(status)
	}
	mu.Lock()
	locked = true
	mu.Unlock()
	status, body := get(t, c, "https://example.com/")
	if status != http.StatusServiceUnavailable || strings.Contains(body, "ghp_quagga") {
		t.Errorf("with the login locked: %d %q", status, body)
	}
	if n := len(u.headers()); n != 1 {
		t.Errorf("the host was reached %d times, once of them without its login", n)
	}
	if strings.Contains(log.String(), "ghp_quagga") {
		t.Error("an error that quoted the value reached the log")
	}

	// Taken back: the open connection is cut, and the next one is a plain
	// tunnel again.
	mu.Lock()
	locked = false
	mu.Unlock()
	if status, _ := get(t, c, "https://example.com/"); status != http.StatusOK {
		t.Fatal(status)
	}
	l.SetLogins(nil)
	if _, err := c.Get("https://example.com/"); err == nil {
		t.Error("after the login was taken back the broker still answered for the host")
	}
	if status, _ := get(t, through(t, l.Socket(), u.roots()), "https://example.com/"); status != http.StatusOK {
		t.Errorf("after the login was taken back the host is not a tunnel again: %d", status)
	}
	if got := u.headers(); got[len(got)-1].Get("Authorization") != "" {
		t.Error("the login was added after it was taken back")
	}
	// A value that would break out of its header is not sent.
	l.SetLogins(map[string]Login{"example.com:443": {Name: "BAD", Header: "Authorization", Value: func() (string, error) { return "a\r\nX-Injected: 1", nil }}})
	before := len(u.headers())
	if status, _ := get(t, through(t, l.Socket(), authorityOf(t, l)), "https://example.com/"); status != http.StatusServiceUnavailable {
		t.Errorf("a value with a line break in it: %d", status)
	}
	if len(u.headers()) != before {
		t.Error("a request went on with a value that breaks its header")
	}
}

// What a lease answers TLS with is its own: another lease's container does
// not trust it, it is good only for the host asked for, and the host being
// taken off the list cuts the connection.
func TestTheAuthorityIsOneLeasesOwn(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	other, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	l.SetLogins(map[string]Login{"example.com:443": bearer("A")})
	other.SetLogins(map[string]Login{"example.com:443": bearer("B")})
	if _, err := through(t, l.Socket(), authorityOf(t, other)).Get("https://example.com/"); err == nil {
		t.Error("one lease's container accepted another lease's authority")
	}
	ca, _ := l.Authority()
	if again, _ := l.Authority(); string(again) != string(ca) {
		t.Error("a lease's authority changed between two askings")
	}
	leaf, err := l.open.leaf("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := leaf.Leaf.VerifyHostname("other.example"); err == nil {
		t.Error("a certificate made for one host is good for another")
	}
	if leaf.Leaf.IsCA {
		t.Error("a host's certificate can sign others")
	}

	c := through(t, l.Socket(), authorityOf(t, l))
	if status, _ := get(t, c, "https://example.com/"); status != http.StatusOK {
		t.Fatal(status)
	}
	l.Set(nil)
	if _, err := c.Get("https://example.com/"); err == nil {
		t.Error("a host taken off the list still answers through its login")
	}

	// Refused before it is made: a login that adds nothing, or a header
	// that is no header.
	for name, g := range map[string]Login{
		"nothing to add":    {Name: "X"},
		"no value":          {Name: "X", Header: "Authorization"},
		"a header in two":   {Name: "X", Header: "Author ization", Value: func() (string, error) { return "v", nil }},
		"a header and line": {Name: "X", Header: "A\r\nB", Value: func() (string, error) { return "v", nil }},
	} {
		if err := l.SetLogins(map[string]Login{"example.com:443": g}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A client certificate is presented by the broker, and its key stays there.
func TestBrokerPresentsAClientCertificate(t *testing.T) {
	u := newUpstream(t, true)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	// Any certificate will do for the far side to count one.
	own, err := l.open.leaf("client.example")
	if err != nil {
		t.Fatal(err)
	}
	var locked atomic.Bool
	l.SetLogins(map[string]Login{"example.com:443": {Name: "CLIENT_CERT", Certificate: func() (*tls.Certificate, error) {
		if locked.Load() {
			return nil, errors.New("locked")
		}
		return own, nil
	}}})
	c := through(t, l.Socket(), authorityOf(t, l))
	if status, _ := get(t, c, "https://example.com/"); status != http.StatusOK {
		t.Fatal(status)
	}
	// The connection it was presented on is still open and good. It is not
	// used once the certificate cannot be opened.
	locked.Store(true)
	if status, _ := get(t, c, "https://example.com/"); status != http.StatusServiceUnavailable {
		t.Errorf("with the certificate locked: %d", status)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.certs != 1 || len(u.seen) != 1 {
		t.Errorf("the host saw %d client certificates in %d requests, want one in one", u.certs, len(u.seen))
	}
}

// A host with a login that resolves to the home network is refused as any
// other is, and its person is told.
func TestALoginDoesNotOpenTheHomeNetwork(t *testing.T) {
	var refused []string
	var mu sync.Mutex
	b, _ := testBroker(t, nil)
	b.DialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, &netsec.DeniedError{}
	}
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"router.example:443"}, Grows: true, Refused: func(target string, why Refusal) {
		mu.Lock()
		defer mu.Unlock()
		if why == Home {
			refused = append(refused, target)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.SetLogins(map[string]Login{"router.example:443": bearer("ROUTER")})
	status, _ := get(t, through(t, l.Socket(), authorityOf(t, l)), "https://router.example/")
	if status != http.StatusForbidden {
		t.Errorf("a login for a host on the home network: %d", status)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(refused) != 1 || refused[0] != "router.example:443" {
		t.Errorf("its person was told %v", refused)
	}
}
