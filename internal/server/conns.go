// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net"
	"net/netip"
	"sync"
)

// Bounds on the connections the box holds open. One costs a stranger
// nothing and costs the box memory and a file, and it needs no more than to
// be left open. A browser uses a handful, and everybody in one household
// can arrive from one address, so a single address is given room for many
// and not for all of them.
const (
	maxConns       = 2048
	maxConnsOfEach = 256
)

// LimitConns bounds how many connections ln holds at once, in all and from
// any one address. One too many is closed as it arrives, and nobody already
// here is cut off.
func LimitConns(ln net.Listener) net.Listener {
	return &limitedConns{Listener: ln, all: maxConns, each: maxConnsOfEach, from: map[netip.Prefix]int{}}
}

type limitedConns struct {
	net.Listener
	all, each int

	mu   sync.Mutex
	open int
	from map[netip.Prefix]int
}

func (l *limitedConns) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		at := network(c.RemoteAddr())
		if !l.take(at) {
			c.Close()
			continue
		}
		return &countedConn{Conn: c, done: sync.OnceFunc(func() { l.give(at) })}, nil
	}
}

func (l *limitedConns) take(at netip.Prefix) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Something on this machine that carries connections here, such as a
	// tunnel, has everybody's under one address.
	here := at.Addr().IsLoopback()
	if l.open >= l.all || !here && l.from[at] >= l.each {
		return false
	}
	l.open++
	l.from[at]++
	return true
}

func (l *limitedConns) give(at netip.Prefix) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open--
	if l.from[at]--; l.from[at] <= 0 {
		delete(l.from, at)
	}
}

// network is what one party is taken to be: an IPv4 address, or the /64 an
// IPv6 one is in, all of which is handed to one household or machine.
func network(a net.Addr) netip.Prefix {
	t, ok := a.(*net.TCPAddr)
	if !ok {
		return netip.Prefix{}
	}
	ip := t.AddrPort().Addr().Unmap().WithZone("")
	bits := ip.BitLen()
	if ip.Is6() && !ip.IsLoopback() {
		bits = 64
	}
	p, _ := ip.Prefix(bits)
	return p
}

type countedConn struct {
	net.Conn
	done func()
}

func (c *countedConn) Close() error {
	defer c.done()
	return c.Conn.Close()
}
