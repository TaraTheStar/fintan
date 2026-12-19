// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

// A front end that serves many sites hands a request to the one it names.
// The login is for one, so that is the only one the broker names.
func TestALoginIsSentUnderItsOwnHostsNameOnly(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH_LOGIN")}); err != nil {
		t.Fatal(err)
	}
	c := through(t, l.Socket(), authorityOf(t, l))
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	req.Host = "attacker.example"
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); string(body) != "hello from example.com" {
		t.Fatalf("the host was asked for another site: %q", body)
	}
}

// A request can tell a proxy which of its headers to drop. The login is
// not the container's, and is sent all the same.
func TestAContainerCannotHaveItsLoginDropped(t *testing.T) {
	u := newUpstream(t, false)
	l, _, _ := openWithLogin(t, u, []string{"example.com:443"})
	if err := l.SetLogins(map[string]Login{"example.com:443": bearer("GH_LOGIN")}); err != nil {
		t.Fatal(err)
	}
	get(t, through(t, l.Socket(), authorityOf(t, l)), "https://example.com/", "Connection", "Authorization", "Authorization", "mine")
	if seen := u.headers(); len(seen) != 1 || seen[0].Get("Authorization") != loginValue {
		t.Fatalf("the host was sent %v", seen)
	}
}

// A tunnel opened to one name does not carry a TLS connection to another.
func TestATunnelCarriesOnlyTheNameItWasOpenedTo(t *testing.T) {
	u := newUpstream(t, false)
	d := &dialRecorder{echo: u.srv.Listener.Addr().String()}
	b, log := testBroker(t, d)
	var mu sync.Mutex
	var told []string
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"example.com:443"}, Refused: func(target string, _ Refusal) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, target)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	shake := func(name string) error {
		_, conn, _ := connect(t, l.Socket(), "example.com:443")
		defer conn.Close()
		return tls.Client(conn, &tls.Config{ServerName: name, InsecureSkipVerify: true}).HandshakeContext(context.Background())
	}
	if err := shake("example.com"); err != nil {
		t.Fatalf("its own name: %v", err)
	}
	if err := shake("EXAMPLE.com"); err != nil {
		t.Fatalf("its own name, spelled otherwise: %v", err)
	}
	if err := shake("other.example"); err == nil {
		t.Fatal("another site was reached through it")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != "other.example:443" {
		t.Errorf("its person was told %v", told)
	}
	if strings.Contains(log.String(), "other.example") {
		t.Error("the log names the host")
	}
}

// What a tunnel carries need not be TLS, and need not begin with the
// container.
func TestATunnelCarriesWhatIsNotTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "SSH-2.0-far\r\n")
			got, _ := io.ReadAll(c)
			io.WriteString(c, "heard "+string(got))
			c.Close()
		}
	}()
	b, _ := testBroker(t, &dialRecorder{echo: ln.Addr().String()})
	l, err := b.Open(Holder{Name: "test", Hosts: []string{"git.example:22"}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, said := range []string{"", "SSH-2.0-near\r\n"} {
		_, conn, br := connect(t, l.Socket(), "git.example:22")
		if line, err := br.ReadString('\n'); err != nil || line != "SSH-2.0-far\r\n" {
			t.Fatalf("the far side spoke first and %q was heard, %v", line, err)
		}
		io.WriteString(conn, said)
		conn.(*net.UnixConn).CloseWrite()
		if got, _ := io.ReadAll(br); string(got) != "heard "+said {
			t.Fatalf("sent %q, got %q", said, got)
		}
	}
}

// A container cannot make the broker hold headers without end, or
// connections.
func TestAContainerCannotFillTheBroker(t *testing.T) {
	b, _ := testBroker(t, &dialRecorder{echo: echoServer(t)})
	l, err := b.Open(Holder{Name: "test", Grows: true})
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
	io.WriteString(c, "CONNECT a.example:443 HTTP/1.1\r\n")
	sent := 0
	for line := "X-Fill: " + strings.Repeat("x", 1000) + "\r\n"; sent < 1<<20; sent += len(line) {
		if _, err := io.WriteString(c, line); err != nil {
			break
		}
	}
	if sent >= 1<<20 {
		t.Error("a megabyte of headers was taken")
	}
}

func TestALeaseServesOnlySoManyConnectionsAtOnce(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := limit(inner, 2)
	got := make(chan net.Conn, 4)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			got <- c
		}
	}()
	for range 3 {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	first := <-got
	<-got
	select {
	case <-got:
		t.Fatal("a third was served beside two")
	case <-time.After(100 * time.Millisecond):
	}
	first.Close()
	first.Close()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the third was never served")
	}
	l.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("a full listener did not close")
	}
}

// An agent's messages are read whole before they are looked at, so one is
// refused by the length it gives.
func TestTheAgentReadsNoMessageLongerThanARealOne(t *testing.T) {
	near, far := net.Pipe()
	defer near.Close()
	ended := make(chan error, 1)
	go func() { ended <- agent.ServeAgent(agent.NewKeyring(), &agentConn{Conn: far}); far.Close() }()
	if keys, err := agent.NewClient(near).List(); err != nil || len(keys) != 0 {
		t.Fatalf("an ordinary message: %v, %v", keys, err)
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], agentMessage+1)
	go near.Write(head[:])
	select {
	case err := <-ended:
		if err != errAgentMessage {
			t.Fatalf("ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a message longer than any real one is being read")
	}
}
