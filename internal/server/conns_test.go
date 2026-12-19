// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net"
	"net/netip"
	"testing"
)

// fromAddr is a listener whose connections come from where the test says.
type fromAddr struct {
	net.Listener
	from chan string
}

type addrConn struct {
	net.Conn
	at     net.Addr
	closed *int
}

func (c addrConn) RemoteAddr() net.Addr { return c.at }
func (c addrConn) Close() error         { *c.closed++; return nil }

var closedConns int

func (l fromAddr) Accept() (net.Conn, error) {
	at, ok := <-l.from
	if !ok {
		return nil, net.ErrClosed
	}
	return addrConn{at: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(at)), closed: &closedConns}, nil
}

func TestConnectionsAreBoundedInAllAndFromEachAddress(t *testing.T) {
	closedConns = 0
	from := make(chan string, 64)
	l := &limitedConns{Listener: fromAddr{from: from}, all: 6, each: 2, from: map[netip.Prefix]int{}}
	next := func(addrs ...string) net.Conn {
		t.Helper()
		for _, a := range addrs {
			from <- a
		}
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if got, want := c.RemoteAddr().String(), addrs[len(addrs)-1]; got != want {
			t.Fatalf("let in %s, want %s", got, want)
		}
		return c
	}
	first := next("192.0.2.1:1")
	next("192.0.2.1:2")
	next("192.0.2.1:3", "192.0.2.2:1") // the third is turned away
	next("[2001:db8::1]:1")
	last := next("[2001:db8::2]:1")
	next("[2001:db8::ffff:3]:1", "[2001:db8:0:1::1]:1") // one household's /64 is one
	if closedConns != 2 || l.open != 6 {
		t.Fatalf("%d turned away and %d open", closedConns, l.open)
	}
	// Full: anybody is turned away until one goes, and one closed twice
	// counts once.
	last.Close()
	last.Close()
	first.Close()
	next("127.0.0.1:1")
	next("127.0.0.1:2")
	if l.open != 6 {
		t.Fatalf("%d open", l.open)
	}
	from <- "198.51.100.1:1"
	close(from)
	if _, err := l.Accept(); err == nil {
		t.Fatal("one was let in past the limit")
	}
}
