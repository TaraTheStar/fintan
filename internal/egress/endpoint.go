// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Endpoint is the sockets one lease answers on, already listening. They are
// made apart from the lease so that they can be made by another process:
// where containers are started by one under an account of its own, the
// sockets have to belong to that account, and it opens them and hands them
// over.
type Endpoint struct {
	// Proxy is where the container's forwarder connects, and Socket the
	// path of it on the host.
	Proxy  net.Listener
	Socket string
	// Agent is where its SSH agent answers, and AgentDir the directory that
	// is in, to be mounted. Both are empty without one.
	Agent    net.Listener
	AgentDir string
	// Gone, when set, is closed if whoever made the sockets has taken them
	// away, as happens when that process ends before this one.
	Gone <-chan struct{}
	// Release removes the sockets from the disk. It is called once, after
	// the listeners are closed.
	Release func()
}

// Close stops both listeners and removes the sockets.
func (e *Endpoint) Close() error {
	err := e.Proxy.Close()
	if e.Agent != nil {
		e.Agent.Close()
	}
	if e.Release != nil {
		e.Release()
	}
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Listen makes the sockets for one lease in dir. agent names the directory
// its SSH agent is in, under dir, and is empty for a lease without one. It
// is the holder's own and the same each time, because a container records
// what is mounted into it when it is made and looks for the same path each
// time it starts.
//
// dir is made 0700, and that is half the access control: a socket is
// reached by whoever can walk to it or has it mounted.
func Listen(dir, agent string) (*Endpoint, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create broker socket dir: %w", err)
	}
	// 0700 even if the directory already existed with looser bits — the
	// permission is half the socket's access control, so it is asserted rather
	// than assumed.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secure broker socket dir: %w", err)
	}
	name, err := socketName()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name+".sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on broker socket: %w", err)
	}
	e := &Endpoint{Proxy: ln, Socket: path, Release: func() { os.Remove(path) }}
	if err := os.Chmod(path, 0o600); err != nil {
		e.Close()
		return nil, fmt.Errorf("secure broker socket: %w", err)
	}
	if agent == "" {
		return e, nil
	}
	e.AgentDir = filepath.Join(dir, agent)
	e.Release = func() { os.Remove(path); os.RemoveAll(e.AgentDir) }
	if e.Agent, err = listenAgent(e.AgentDir); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// listenAgent makes an SSH agent's socket. The directory and the socket
// are open to everyone, since the container that is given them runs as
// users this account is not; the directory above is what keeps the rest of
// the machine out.
func listenAgent(dir string) (net.Listener, error) {
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return nil, fmt.Errorf("make the directory for the container's SSH agent: %w", err)
	}
	if err := os.Chmod(dir, 0o711); err != nil {
		return nil, fmt.Errorf("open the directory for the container's SSH agent: %w", err)
	}
	path := filepath.Join(dir, AgentSocket)
	// What a process that was killed left there.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("clear the container's SSH agent: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen for the container's SSH agent: %w", err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return nil, fmt.Errorf("open the container's SSH agent: %w", err)
	}
	return ln, nil
}
