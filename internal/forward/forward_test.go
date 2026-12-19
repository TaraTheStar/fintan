// SPDX-License-Identifier: AGPL-3.0-or-later

package forward

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// unixEcho stands in for the daemon's broker socket: it uppercases what it is
// sent, so a test can prove bytes crossed in both directions rather than merely
// that something connected.
func unixEcho(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ftf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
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
	return sock
}

// start runs a forwarder on a free port and returns its address.
func start(t *testing.T, socket string) string {
	t.Helper()
	// Take a port, release it, and hand it straight to the forwarder. The small
	// bind-after-close race is acceptable in a test (the same trade
	// internal/daemon's freeAddr makes).
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	probe.Close()

	stop := make(chan struct{})
	ready := make(chan struct{})
	errc := make(chan error, 1)
	go func() { errc <- Run(Options{Listen: addr, Socket: socket, Ready: ready}, stop) }()
	t.Cleanup(func() {
		close(stop)
		select {
		case <-errc:
		case <-time.After(5 * time.Second):
			t.Error("forwarder did not stop within 5s")
		}
	})
	select {
	case <-ready:
	case err := <-errc:
		t.Fatalf("forwarder failed to start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("forwarder never became ready")
	}
	return addr
}

// The whole mechanism: a TCP connection reaches a unix socket, both ways.
func TestForwardCarriesBytesBothWays(t *testing.T) {
	addr := start(t, unixEcho(t))

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))

	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "PING" {
		t.Errorf("carried %q, want %q", buf, "PING")
	}
}

// Several connections are carried independently — a forwarder serves a whole
// container, not one request.
func TestForwardHandlesConcurrentConnections(t *testing.T) {
	addr := start(t, unixEcho(t))

	done := make(chan string, 8)
	for i := range 8 {
		go func(i int) {
			c, err := net.Dial("tcp", addr)
			if err != nil {
				done <- "dial: " + err.Error()
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			msg := fmt.Sprintf("ping%d", i)
			c.Write([]byte(msg))
			buf := make([]byte, len(msg))
			if _, err := io.ReadFull(c, buf); err != nil {
				done <- "read: " + err.Error()
				return
			}
			done <- string(buf)
		}(i)
	}
	for i := range 8 {
		got := <-done
		if !strings.HasPrefix(got, "PING") {
			t.Errorf("connection %d got %q", i, got)
		}
	}
}

// A broker socket that is not there — the lease was closed, or never
// opened — must read as "no egress", not as an error the box can do anything
// with. The connection is accepted and closed; nothing is invented.
func TestForwardWithNoBrokerClosesTheConnection(t *testing.T) {
	addr := start(t, "/tmp/ftf-nonexistent-socket-should-not-exist.sock")

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	c.Write([]byte("ping"))
	if _, err := io.ReadFull(c, make([]byte, 1)); err == nil {
		t.Error("the forwarder produced bytes with no broker behind it")
	}
}

// The forwarder survives one failed connection and serves the next. A task
// whose first request fails should be able to make a second.
func TestForwardSurvivesAFailedConnection(t *testing.T) {
	socket := unixEcho(t)
	addr := start(t, socket)

	// A connection that hangs up immediately.
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
	}
	// The next one still works.
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	c.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("the forwarder stopped serving after a failed connection: %v", err)
	}
	if string(buf) != "PING" {
		t.Errorf("carried %q, want %q", buf, "PING")
	}
}

// The forwarder is transparent to the protocol it carries: it must not parse,
// buffer or rewrite. A CONNECT handshake plus tunnelled bytes crosses intact,
// which is the actual traffic shape a box's proxy client produces.
func TestForwardIsTransparentToCONNECT(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ftf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	// A stand-in broker: read the CONNECT line, answer 200, then echo.
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if strings.TrimSpace(line) == "" {
						break
					}
				}
				c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				io.Copy(c, br)
			}()
		}
	}()

	addr := start(t, sock)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))

	fmt.Fprintf(c, "CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443\r\n\r\n")
	br := bufio.NewReader(c)
	status, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "200") {
		t.Fatalf("status = %q", strings.TrimSpace(status))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) == "" {
			break
		}
	}
	// Bytes after the handshake are the tunnel, and must cross unaltered.
	c.Write([]byte("tunnelled"))
	buf := make([]byte, 9)
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "tunnelled" {
		t.Errorf("the tunnel carried %q, want %q — the forwarder is not transparent", buf, "tunnelled")
	}
}

// Missing configuration is refused rather than defaulted. A forwarder that
// invented a socket path would be a forwarder pointing somewhere nobody chose.
func TestForwardRefusesIncompleteOptions(t *testing.T) {
	stop := make(chan struct{})
	close(stop)
	if err := Run(Options{Listen: "127.0.0.1:0"}, stop); err == nil {
		t.Error("Run accepted an empty socket path")
	}
	if err := Run(Options{Socket: "/tmp/x.sock"}, stop); err == nil {
		t.Error("Run accepted an empty listen address")
	}
}
