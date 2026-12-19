// SPDX-License-Identifier: AGPL-3.0-or-later

// Package celltest provides a cell.Runner that starts nothing, for tests of
// what sits above the containers.
package celltest

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	pathpkg "path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
)

// Exec is one command the Runner was asked to run.
type Exec struct {
	Name string
	Env  []string
	// Handed is what the command was handed as variables.
	Handed  []cell.Var
	Command string
}

// Runner records what it is asked and keeps the state a real one would:
// which containers exist and which are running. Its zero value is usable.
type Runner struct {
	// Reply answers a command. nil answers with nothing and exit 0.
	Reply func(name, command string) cell.Result
	// RangeCount is how many ranges of users the account has. Zero means
	// sixteen, an ordinary account's.
	RangeCount int

	mu      sync.Mutex
	made    map[string]cell.Spec
	running map[string]bool
	execs   []Exec
	removed []string
	stopped []string
	files   map[string][]byte
}

// Ensure implements cell.Runner.
func (r *Runner) Ensure(_ context.Context, spec cell.Spec) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.made == nil {
		r.made, r.running = map[string]cell.Spec{}, map[string]bool{}
	}
	r.made[spec.Name] = spec
	r.running[spec.Name] = true
	if spec.Socket == "" {
		return "", nil
	}
	return Proxy, nil
}

// Proxy is the proxy address a container with a lease is told of.
const Proxy = "http://10.89.0.2:8080"

// Try asks for a host the way something running in the container would:
// a CONNECT through the socket of the container's lease, which is where its
// forwarder would carry one. It answers with the status the broker gave, or
// 0 when the container has no lease or the socket is gone.
func (r *Runner) Try(name, host string) int {
	r.mu.Lock()
	socket := r.made[name].Socket
	r.mu.Unlock()
	if socket == "" {
		return 0
	}
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return 0
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Fetch gets a page the way a program in the container would: a CONNECT
// through its lease, then TLS, trusting the authority that was put in the
// container and nothing else. It answers with the status and the body, or
// an error when the host's certificate is not one the container trusts.
func (r *Runner) Fetch(name, host, path string) (int, string, error) {
	r.mu.Lock()
	socket := r.made[name].Socket
	authority := r.files[r.where(name, cell.AuthorityPath)]
	r.mu.Unlock()
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return 0, "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, "", nil
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(authority)
	tc := tls.Client(c, &tls.Config{ServerName: host, RootCAs: roots})
	if err := tc.Handshake(); err != nil {
		return 0, "", err
	}
	_, _ = fmt.Fprintf(tc, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, host)
	resp, err = http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

// Agent is the socket of the SSH agent a container was given.
func (r *Runner) Agent(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.made[name].Agent + "/agent"
}

// Exec implements cell.Runner.
func (r *Runner) Exec(ctx context.Context, name string, env []string, handed []cell.Var, command string) (cell.Result, error) {
	if res, ok := r.own(name, command); ok {
		return res, nil
	}
	r.mu.Lock()
	r.execs = append(r.execs, Exec{Name: name, Env: env, Handed: handed, Command: command})
	reply := r.Reply
	r.mu.Unlock()
	if reply == nil {
		return cell.Result{}, nil
	}
	return reply(name, command), nil
}

// Put implements cell.Runner. A file under the kept directory is its
// person's, and is there in every container of theirs.
func (r *Runner) Put(_ context.Context, name, path string, in io.Reader) error {
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.files == nil {
		r.files = map[string][]byte{}
	}
	r.files[r.where(name, path)] = b
	return nil
}

// Get implements cell.Runner.
func (r *Runner) Get(_ context.Context, name, path string, w io.Writer) error {
	r.mu.Lock()
	b, ok := r.files[r.where(name, path)]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("read the file: cat: can't open '%s': No such file or directory", path)
	}
	_, err := w.Write(b)
	return err
}

// GetInside implements cell.Runner. There are no links here.
func (r *Runner) GetInside(ctx context.Context, name, path string, most int64, w io.Writer) error {
	var all bytes.Buffer
	if err := r.Get(ctx, name, path, &all); err != nil {
		return err
	}
	_, err := w.Write(all.Next(int(most)))
	return err
}

// GetFolder implements cell.Runner. The archive is a real one.
func (r *Runner) GetFolder(_ context.Context, name, path string, w io.Writer) error {
	r.mu.Lock()
	held := r.under(name, path)
	r.mu.Unlock()
	if len(held) == 0 && path != cell.WorkPath && path != cell.KeepPath {
		return fmt.Errorf("read the file: %s: No such file or directory", path)
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, at := range slices.Sorted(maps.Keys(held)) {
		if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(at, pathpkg.Dir(path)+"/"), Mode: 0o644, Size: int64(len(held[at]))}); err != nil {
			return err
		}
		if _, err := tw.Write(held[at]); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

// under is every file beneath a folder, by its path. r.mu is held.
func (r *Runner) under(name, folder string) map[string][]byte {
	out := map[string][]byte{}
	for k, b := range r.files {
		if _, path, _ := strings.Cut(k, "\x00"); r.where(name, path) == k && strings.HasPrefix(path, folder+"/") {
			out[path] = b
		}
	}
	return out
}

// Delete implements cell.Runner.
func (r *Runner) Delete(_ context.Context, name, path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.files, r.where(name, path))
	return nil
}

// DeleteFolder implements cell.Runner.
func (r *Runner) DeleteFolder(_ context.Context, name, path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for at := range r.under(name, path) {
		delete(r.files, r.where(name, at))
	}
	return nil
}

// RemoveKeep implements cell.Runner.
func (r *Runner) RemoveKeep(ctx context.Context, keep string) error {
	return r.EmptyKeep(ctx, cell.Spec{Keep: keep})
}

// EmptyKeep implements cell.Runner.
func (r *Runner) EmptyKeep(_ context.Context, spec cell.Spec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.files {
		if strings.HasPrefix(k, spec.Keep+"\x00") {
			delete(r.files, k)
		}
	}
	return nil
}

// where is the key a file is held under: its container for a file of the
// container's own, its person's kept directory otherwise. r.mu is held.
func (r *Runner) where(name, path string) string {
	if strings.HasPrefix(path, cell.KeepPath+"/") {
		return r.made[name].Keep + "\x00" + path
	}
	return name + "\x00" + path
}

// own answers the commands the Manager runs for itself, which a real
// container would, such as listing files.
func (r *Runner) own(name, command string) (cell.Result, bool) {
	if strings.HasPrefix(command, "chmod 755 ") {
		// Setting the container up for an SSH key.
		return cell.Result{}, true
	}
	if strings.Contains(command, "fintan-container-begin") {
		// Trusting the lease's authority. What Fetch trusts is the file.
		return cell.Result{}, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.HasPrefix(command, "[ -d '"):
		quoted, _, _ := strings.Cut(strings.TrimPrefix(command, "[ -d '"), "' ] ||")
		folder := strings.ReplaceAll(quoted, `'\''`, "'")
		held := r.under(name, folder)
		if len(held) == 0 && folder != cell.WorkPath && folder != cell.KeepPath {
			return cell.Result{ExitCode: 4}, true
		}
		seen := map[string]bool{}
		for path, b := range held {
			if first, _, deeper := strings.Cut(strings.TrimPrefix(path, folder+"/"), "/"); deeper {
				seen["d 4096 1700000000 "+folder+"/"+first] = true
			} else {
				seen[fmt.Sprintf("f %d 1700000000 %s", len(b), path)] = true
			}
		}
		return cell.Result{Output: strings.Join(slices.Sorted(maps.Keys(seen)), "\n") + "\n"}, true
	}
	return cell.Result{}, false
}

// Stop implements cell.Runner.
func (r *Runner) Stop(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = append(r.stopped, name)
	if r.running != nil {
		r.running[name] = false
	}
	return nil
}

// Remove implements cell.Runner.
func (r *Runner) Remove(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, name)
	for k := range r.files {
		if strings.HasPrefix(k, name+"\x00") {
			delete(r.files, k)
		}
	}
	delete(r.made, name)
	delete(r.running, name)
	return nil
}

// List implements cell.Runner.
func (r *Runner) List(context.Context) ([]cell.Info, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []cell.Info
	for name, s := range r.made {
		out = append(out, cell.Info{Name: name, Person: s.Person, Conversation: s.Conversation, Running: r.running[name]})
	}
	return out, nil
}

// Kept implements cell.Runner.
func (r *Runner) Kept(_ context.Context, keep string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int
	for k, b := range r.files {
		if strings.HasPrefix(k, keep+"\x00") {
			n += len(b)
		}
	}
	return int64(n+1023) / 1024 * 1024, nil
}

// Written implements cell.Runner.
func (r *Runner) Written(context.Context, string) (int64, error) { return 0, nil }

// Ranges implements cell.Runner.
func (r *Runner) Ranges(context.Context) (int, error) {
	if r.RangeCount == 0 {
		return 16, nil
	}
	return r.RangeCount, nil
}

// Execs is every command run so far, in order.
func (r *Runner) Execs() []Exec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Exec(nil), r.execs...)
}

// Containers is every container that exists, by name.
func (r *Runner) Containers() map[string]cell.Spec {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]cell.Spec, len(r.made))
	for k, v := range r.made {
		out[k] = v
	}
	return out
}

// Running reports whether a container exists and is running.
func (r *Runner) Running(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[name]
}

// Removed is every name removal was asked for, in order.
func (r *Runner) Removed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.removed...)
}

var _ cell.Runner = (*Runner)(nil)
