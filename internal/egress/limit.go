// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a container may make the broker hold. The process on the far side of
// its sockets is the box's own, and a container that could make it run out
// of memory would end everybody's.
const (
	// leaseConns is how many connections one lease serves at once. More
	// wait to be accepted, in the kernel and not here.
	leaseConns = 256
	// connectHeader is the most a CONNECT and its headers may come to.
	connectHeader = 16 << 10
	// requestHeader is the same for a request to a host with a login,
	// which can carry a site's cookies.
	requestHeader = 64 << 10
	// agentMessage is the longest message its SSH agent reads, which is
	// the most OpenSSH's own reads.
	agentMessage = 256 << 10
)

// limited is a listener that has at most so many connections open.
type limited struct {
	net.Listener
	room chan struct{}
	done chan struct{}
	once sync.Once
}

func limit(l net.Listener, most int) *limited {
	return &limited{Listener: l, room: make(chan struct{}, most), done: make(chan struct{})}
}

func (l *limited) Accept() (net.Conn, error) {
	select {
	case l.room <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.room
		return nil, err
	}
	return &limitedConn{Conn: c, leave: func() { <-l.room }}, nil
}

func (l *limited) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	once  sync.Once
	leave func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.leave)
	return err
}

// CloseWrite is what lets a tunnel end in one direction only. Without it
// here the wrapped connection's own would be hidden.
func (c *limitedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

var errAgentMessage = errors.New("a message too long for an SSH agent")

// agentConn reads an SSH agent's messages and refuses one that says it is
// longer than any real one. The library allocates what a message says it
// will be before reading it, and allows far more.
type agentConn struct {
	net.Conn
	head []byte // of a message's length, what has not been passed on
	left uint32 // of the message itself, what has not been read
}

func (c *agentConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(c.head) == 0 && c.left == 0 {
		var head [4]byte
		if _, err := io.ReadFull(c.Conn, head[:]); err != nil {
			return 0, err
		}
		if c.left = binary.BigEndian.Uint32(head[:]); c.left > agentMessage {
			return 0, errAgentMessage
		}
		c.head = head[:]
	}
	if len(c.head) > 0 {
		n := copy(p, c.head)
		c.head = c.head[n:]
		return n, nil
	}
	if uint32(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.Conn.Read(p)
	c.left -= uint32(n)
	return n, err
}

// extensionECH is the number of the extension an encrypted hello is in.
const extensionECH = 0xfe0d

// errSeen ends a handshake that was only begun to read a name.
var errSeen = errors.New("seen")

// helloName reads the start of what a container sends through a tunnel and
// returns the host it names, if it speaks TLS and names one, with the bytes
// read, which are still to be sent on.
//
// A front end that serves many sites picks one by this name, so a tunnel
// opened to an approved host would otherwise carry a connection to any
// other behind the same address. What is asked for once the connection is
// encrypted cannot be read here: a front end that lets a request name a
// site other than the one its connection did still serves it.
//
// A hello that is itself encrypted is refused. It shows outside only the
// name of the front end, which a container can make the approved host's,
// and the front end opens it and serves the name inside. Clients turn it on
// only when told to, and a browser that sends a pretend one when it has
// nothing to encrypt is refused with them: the two cannot be told apart
// from here, which is what they are for.
func helloName(r io.Reader) (name string, read []byte, err error) {
	var first [1]byte
	if n, _ := r.Read(first[:]); n == 0 {
		// It has nothing to say and may still be listening.
		return "", nil, nil
	}
	const handshakeRecord = 0x16
	if first[0] != handshakeRecord {
		return "", first[:], nil
	}
	var kept bytes.Buffer
	kept.Write(first[:])
	src := &helloConn{r: io.MultiReader(bytes.NewReader(first[:]), io.TeeReader(r, &kept))}
	hidden := false
	err = tls.Server(src, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		name, hidden = h.ServerName, slices.Contains(h.Extensions, extensionECH)
		return nil, errSeen
	}}).Handshake()
	if !errors.Is(err, errSeen) {
		return "", kept.Bytes(), errors.New("the start of a TLS connection could not be read")
	}
	if hidden {
		return "", kept.Bytes(), errors.New("the connection hid the name it is for in an encrypted hello")
	}
	return strings.TrimSuffix(strings.ToLower(name), "."), kept.Bytes(), nil
}

// helloConn is a connection that is read and never answered.
type helloConn struct{ r io.Reader }

func (c *helloConn) Read(p []byte) (int, error)       { return c.r.Read(p) }
func (c *helloConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *helloConn) Close() error                     { return nil }
func (c *helloConn) LocalAddr() net.Addr              { return &net.UnixAddr{} }
func (c *helloConn) RemoteAddr() net.Addr             { return &net.UnixAddr{} }
func (c *helloConn) SetDeadline(time.Time) error      { return nil }
func (c *helloConn) SetReadDeadline(time.Time) error  { return nil }
func (c *helloConn) SetWriteDeadline(time.Time) error { return nil }
