// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bufio"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ask sends one request the way BusyBox's wget does: the whole address on
// the request line, and its own side ended before the answer comes.
func ask(t *testing.T, l *Lease, method, url, host, body string) (int, string) {
	t.Helper()
	c, err := net.Dial("unix", l.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", method, url, host, len(body), body)
	if err := c.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func TestBrokerFetchesAnAddressAskedForWhole(t *testing.T) {
	u := newUpstream(t, false)
	l, d, log := openWithLogin(t, u, []string{"example.com:443"})

	if code, body := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != 200 || body != "hello from example.com" {
		t.Errorf("GET: %d %q", code, body)
	}
	// /slowly answers in parts, well after the client has ended its side.
	if code, body := ask(t, l, "POST", "https://example.com/slowly", "example.com", "sent up"); code != 200 || body != "sent up" {
		t.Errorf("POST: %d %q", code, body)
	}
	// The host asked for is the one in the address, whatever Host says.
	if code, body := ask(t, l, "GET", "https://example.com/", "other.example", ""); code != 200 || body != "hello from example.com" {
		t.Errorf("with another Host: %d %q", code, body)
	}
	for _, addr := range d.dialed() {
		if addr != "example.com:443" {
			t.Errorf("dialled %q", addr)
		}
	}
	if strings.Contains(log.String(), "example.com") {
		t.Errorf("the log names the host:\n%s", log)
	}
}

func TestAnAddressAskedForWholeIsHeldToTheList(t *testing.T) {
	u := newUpstream(t, false)
	d := &dialRecorder{echo: u.srv.Listener.Addr().String()}
	b, _ := testBroker(t, d)
	b.Roots = u.roots()
	var refused []string
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"example.com:443"}, Grows: true,
		Refused: func(target string, _ Refusal) { refused = append(refused, target) }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	for _, url := range []string{"https://other.example/", "https://example.com:8443/"} {
		if code, _ := ask(t, l, "GET", url, "example.com", ""); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", url, code)
		}
	}
	if got := strings.Join(refused, " "); got != "other.example:443 example.com:8443" {
		t.Errorf("refused = %q", got)
	}
	if code, _ := ask(t, l, "GET", "http://example.com:443/", "example.com:443", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("plain HTTP: %d, want 405", code)
	}
	if got := d.dialed(); len(got) != 0 {
		t.Errorf("dialled %v for what was refused", got)
	}
	l.Set(nil)
	if code, _ := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != http.StatusForbidden {
		t.Errorf("once the host was taken back: %d, want 403", code)
	}
}

// The container cannot check the host's certificate, so the broker must.
func TestAnAddressAskedForWholeNeedsAGoodCertificate(t *testing.T) {
	u := newUpstream(t, false)
	b, _ := testBroker(t, &dialRecorder{echo: u.srv.Listener.Addr().String()})
	b.Roots = x509.NewCertPool()
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"example.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if code, _ := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != http.StatusBadGateway {
		t.Errorf("an unknown certificate: %d, want 502", code)
	}
	if got := u.headers(); len(got) != 0 {
		t.Errorf("the host was sent %d requests", len(got))
	}
}

func TestAnAddressAskedForWholeDoesNotOpenTheHomeNetwork(t *testing.T) {
	b, _ := testBroker(t, nil)
	var why []Refusal
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"127.0.0.1:443"},
		Refused: func(_ string, r Refusal) { why = append(why, r) }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if code, _ := ask(t, l, "GET", "https://127.0.0.1/", "127.0.0.1", ""); code != http.StatusForbidden {
		t.Errorf("this machine: %d, want 403", code)
	}
	if len(why) != 1 || why[0] != Home {
		t.Errorf("refused = %v, want Home", why)
	}
}

// A login given after a request without one is used, and used no longer once
// it is taken back.
func TestAnAddressAskedForWholeIsGivenItsLogin(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	sent := func() string {
		t.Helper()
		if code, body := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != 200 {
			t.Fatalf("%d %q", code, body)
		}
		seen := u.headers()
		return seen[len(seen)-1].Get("Authorization")
	}
	if got := sent(); got != "" {
		t.Errorf("with no login: %q", got)
	}
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH")}); err != nil {
		t.Fatal(err)
	}
	if got := sent(); got != loginValue {
		t.Errorf("with a login: %q", got)
	}
	if err := l.SetLogins(nil); err != nil {
		t.Fatal(err)
	}
	if got := sent(); got != "" {
		t.Errorf("once it was taken back: %q", got)
	}
}

func hanging(t *testing.T) (*Lease, chan struct{}) {
	t.Helper()
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		arrived <- struct{}{}
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	b, _ := testBroker(t, &dialRecorder{echo: srv.Listener.Addr().String()})
	b.Roots = x509.NewCertPool()
	b.Roots.AddCert(srv.Certificate())
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"example.com:443"}, Grows: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, arrived
}

func TestTakingAHostBackCutsAnAddressAskedForWhole(t *testing.T) {
	l, arrived := hanging(t)
	go func() {
		<-arrived
		l.Set(nil)
	}()
	if code, _ := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != http.StatusBadGateway {
		t.Errorf("%d, want 502", code)
	}
}

func TestAStalledAddressAskedForWholeIsGivenUp(t *testing.T) {
	was := askedIdle
	askedIdle = 200 * time.Millisecond
	t.Cleanup(func() { askedIdle = was })
	l, _ := hanging(t)
	if code, _ := ask(t, l, "GET", "https://example.com/", "example.com", ""); code != http.StatusBadGateway {
		t.Errorf("%d, want 502", code)
	}
}
