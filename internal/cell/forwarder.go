// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// forwarderPort is the port the forwarder listens on, on the container's
// own network.
const forwarderPort = "8080"

const (
	labelForwarder = "fintan.forwarder"
	labelSocket    = "fintan.socket"
)

func forwarderOf(name string) string { return name + "-fwd" }

// StageForwarder prepares the directory the forwarder runs from: fintan's
// own binary, copied in, and an empty directory to mount the socket on.
//
// The forwarder is fintan's own code run from a bare directory, with no
// image. An image is something to pull from a registry before a container
// can reach anything, and something else to trust; the binary is already
// here and is the same build as the broker it speaks to. It has to be
// linked statically, because the directory holds no loader and no libc.
func StageForwarder(dir string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find fintan's own binary to run as the forwarder: %w", err)
	}
	return stageBinary(dir, self)
}

func stageBinary(dir, self string) error {
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o755); err != nil {
		return fmt.Errorf("prepare the forwarder's directory: %w", err)
	}
	staged := filepath.Join(dir, "fintan")

	if err := requireStatic(self); err != nil {
		return err
	}
	src, err := os.Stat(self)
	if err != nil {
		return fmt.Errorf("read fintan's own binary: %w", err)
	}
	// A copy that is as new as the binary and the same size is left alone,
	// so starting the box does not rewrite a file running forwarders hold.
	if dst, err := os.Stat(staged); err == nil && !dst.ModTime().Before(src.ModTime()) && dst.Size() == src.Size() {
		return nil
	}
	in, err := os.Open(self)
	if err != nil {
		return fmt.Errorf("open fintan's own binary: %w", err)
	}
	defer in.Close()
	// Written beside and renamed, so a forwarder never starts from half a
	// file.
	tmp := staged + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("copy the forwarder's binary: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return fmt.Errorf("copy the forwarder's binary: %w", err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("copy the forwarder's binary: %w", err)
	}
	if err := os.Rename(tmp, staged); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("copy the forwarder's binary: %w", err)
	}
	return nil
}

// requireStatic refuses a binary that needs a loader. Run from a bare
// directory such a binary fails with "no such file or directory", naming
// the binary that is plainly there, which says nothing of the cause.
func requireStatic(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return nil // not an ELF file, and so not this check's to judge
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return fmt.Errorf("fintan's own binary (%s) is dynamically linked, so it cannot run as the forwarder a "+
				"container reaches the network through, which runs from a directory holding no loader and no libc: "+
				"build it with CGO_ENABLED=0, as `make` does", path)
		}
	}
	return nil
}

// ForwarderArgs builds the arguments that start a container's forwarder.
//
// The forwarder is the one thing besides the container on its network, and
// the one path off it: it carries bytes between its port and the socket of
// the container's lease, and decides nothing. It is not the container and
// shares nothing with it but the network, so what runs in the container
// cannot reach the socket itself, only the port.
//
// It runs as the account's own user and not in a person's range, because
// the socket is that user's and closed to every other. It is given nothing
// to do anything with: no capability, a root it cannot write, and little
// memory.
func ForwarderArgs(box, name, socket, rootfs string) []string {
	return []string{
		"run", "-d", "--name", forwarderOf(name),
		"--label", labelBox + "=" + box,
		"--label", labelForwarder + "=" + name,
		"--label", labelSocket + "=" + socket,
		"--network", networkOf(name), "--dns", "none", "--no-hosts",
		"--volume", socket + ":/run/egress.sock",
		"--cap-drop", "all", "--security-opt", "no-new-privileges", "--read-only",
		"--memory", "64m", "--memory-swap", "64m", "--pids-limit", "64",
		"--rootfs", rootfs,
		"/fintan", "forward", "--listen", ":" + forwarderPort, "--socket", "/run/egress.sock",
	}
}

// ProxyEnv is what a command is given to find the forwarder. Both cases are
// set because programs disagree about which they read, and NO_PROXY is set
// empty so nothing the image sets sends a request round the proxy, where it
// would only fail.
//
// The address is a literal, since the network has no resolver.
func ProxyEnv(url string) []string {
	if url == "" {
		return nil
	}
	return []string{
		"HTTP_PROXY=" + url, "HTTPS_PROXY=" + url,
		"http_proxy=" + url, "https_proxy=" + url,
		"NO_PROXY=", "no_proxy=",
	}
}

// forward makes sure a container's forwarder is running on its network and
// answers with the proxy address to give a command.
func (p *Podman) forward(ctx context.Context, name, socket string) (string, error) {
	if p.Rootfs == "" {
		return "", fmt.Errorf("no directory was prepared for the forwarder to run from")
	}
	fwd := forwarderOf(name)
	const state = `{{.State.Running}} {{index .Config.Labels "` + labelSocket + `"}}`
	out, err := p.run(ctx, stepTimeout, "container", "inspect", "-f", state, fwd)
	if err == nil {
		running, held, _ := strings.Cut(strings.TrimSpace(out), " ")
		switch {
		case held != socket:
			// It holds the socket of a lease that has closed, from a daemon
			// before this one. It is made again on this lease's.
			if out, err := p.run(ctx, stepTimeout, "container", "rm", "--force", "--ignore", "--time", "0", fwd); err != nil {
				return "", fmt.Errorf("remove a forwarder left behind: %w (%s)", err, out)
			}
			err = fmt.Errorf("removed")
		case running != "true":
			if out, err := p.run(ctx, stepTimeout, "start", fwd); err != nil {
				return "", fmt.Errorf("start the forwarder: %w (%s)", err, out)
			}
		}
	}
	if err != nil {
		if out, err := p.run(ctx, stepTimeout, ForwarderArgs(p.Box, name, socket, p.Rootfs)...); err != nil {
			return "", fmt.Errorf("start the forwarder: %w (%s)", err, out)
		}
	}
	// A forwarder that starts and dies at once would otherwise show up as
	// a container that cannot reach its proxy, some way from the cause.
	if err := p.forwarderRunning(ctx, fwd); err != nil {
		return "", err
	}
	ip, err := p.forwarderIP(ctx, fwd)
	if err != nil {
		return "", err
	}
	return "http://" + ip + ":" + forwarderPort, nil
}

func (p *Podman) forwarderRunning(ctx context.Context, fwd string) error {
	for range 20 {
		out, err := p.run(ctx, stepTimeout, "container", "inspect", "-f", "{{.State.Running}}", fwd)
		if err == nil && strings.TrimSpace(out) == "true" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	logs, _ := p.run(ctx, stepTimeout, "logs", fwd)
	state, _ := p.run(ctx, stepTimeout, "container", "inspect", "-f", "{{.State.Status}} exit={{.State.ExitCode}}", fwd)
	return fmt.Errorf("the forwarder did not stay up (%s); it wrote: %q", state, logs)
}

// forwarderIP reads the forwarder's address. It is asked for after the
// forwarder is running and still tried more than once: a container is
// "running" a moment before its address is recorded, and an empty one would
// become a proxy address with no host in it.
func (p *Podman) forwarderIP(ctx context.Context, fwd string) (string, error) {
	const format = "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"
	var last string
	for range 25 {
		out, err := p.run(ctx, stepTimeout, "container", "inspect", "-f", format, fwd)
		if err == nil {
			if ip := strings.TrimSpace(out); ip != "" && ip != "<no value>" {
				return ip, nil
			}
		}
		last = out
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("the forwarder was never given an address (%s)", last)
}
