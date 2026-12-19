// SPDX-License-Identifier: AGPL-3.0-or-later

// Package forward is the dumb pipe that carries a container's proxy traffic
// off its isolated network and onto the daemon's unix socket. It is the whole
// of `fintan forward`.
//
// It exists because of a measured fact about rootless podman: the bridge of a
// `--internal` network lives inside the rootless network namespace, so it is
// invisible from the host and a host process cannot bind an address on it.
// Bind mounts are unaffected by network mode, so a
// container on that network can hold a unix socket the daemon is listening on
// even though it cannot reach any address the daemon could bind. This package
// is the few dozen lines that turn that socket into a `host:port` the box's
// ordinary tooling — curl, git, every language's HTTP client — knows how to
// use as a proxy.
//
// Three properties it must keep, none of them incidental:
//
//   - **It holds nothing.** No credential, no allowlist, no policy. Every
//     authorisation decision belongs to the broker on the far side of the
//     socket, and this end cannot make one. That is why it is safe for it to be
//     the one component sitting on the box's own network.
//   - **It is fintan's own binary.** Not `alpine/socat`, which would put
//     a community image in the position that bridges the box's
//     network to the daemon, but the static binary this repo already
//     builds, run with `--rootfs`. No image, no registry, no pull, nothing to
//     keep patched, and it works offline.
//   - **It is not a security boundary.** Anything that can reach the listener
//     can reach the socket. The boundary is the broker's allowlist and the
//     absence of a default route on the box's network, both of which sit
//     elsewhere on purpose.
package forward

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Options configures one forwarder.
type Options struct {
	// Listen is the TCP address to accept on, inside the box's network —
	// conventionally ":8080", reached by the box at the forwarder's address on
	// that network.
	Listen string
	// Socket is the bind-mounted path of the broker socket its lease opened.
	Socket string
	// Ready, when non-nil, is closed once the listener is accepting. Tests use
	// it instead of sleeping; the podman path does not need it.
	Ready chan<- struct{}
}

// Run accepts on opt.Listen and carries every connection to opt.Socket until
// stop is closed. It returns when the listener is closed, never on a single
// connection's failure — a task whose first request fails should be able to
// make a second.
func Run(opt Options, stop <-chan struct{}) error {
	if opt.Socket == "" {
		return errors.New("forward: no broker socket given")
	}
	if opt.Listen == "" {
		return errors.New("forward: no listen address given")
	}
	ln, err := net.Listen("tcp", opt.Listen)
	if err != nil {
		return fmt.Errorf("forward: listen %s: %w", opt.Listen, err)
	}
	defer ln.Close()

	if opt.Ready != nil {
		close(opt.Ready)
	}

	// Closing the listener is what unblocks Accept; there is no polling.
	done := make(chan struct{})
	go func() {
		select {
		case <-stop:
			ln.Close()
		case <-done:
		}
	}()
	defer close(done)

	var conns sync.WaitGroup
	var pause time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			// A closed listener is the ordinary end of a forwarder's life.
			if errors.Is(err, net.ErrClosed) {
				break
			}
			// Anything else is expected to pass, and usually means there is
			// nothing left to open a connection with. Asking again at once
			// would spin for as long as that lasted, so each failure in a
			// row waits longer, up to a second.
			pause = min(max(2*pause, 5*time.Millisecond), time.Second)
			select {
			case <-stop:
			case <-time.After(pause):
			}
			continue
		}
		pause = 0
		conns.Go(func() { carry(c, opt.Socket) })
	}
	conns.Wait()
	return nil
}

// carry joins one accepted connection to a fresh connection to the socket and
// copies until both directions end. A failure to reach the socket simply closes
// the box's connection: the broker's absence must read as "no egress", which is
// the direction this whole design falls in when anything goes wrong.
func carry(box net.Conn, socket string) {
	defer box.Close()
	daemon, err := net.Dial("unix", socket)
	if err != nil {
		return
	}
	defer daemon.Close()

	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.Copy(daemon, box)
		halfClose(daemon)
	})
	wg.Go(func() {
		_, _ = io.Copy(box, daemon)
		halfClose(box)
	})
	wg.Wait()
}

// halfClose shuts the write side so the peer sees EOF while the other direction
// keeps flowing — a proxied response can still be in flight when the request
// body ends.
func halfClose(c net.Conn) {
	type closeWriter interface{ CloseWrite() error }
	if cw, ok := c.(closeWriter); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}
