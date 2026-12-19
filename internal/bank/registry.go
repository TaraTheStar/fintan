// SPDX-License-Identifier: AGPL-3.0-or-later

package bank

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Registry is the daemon's open-bank map: it resolves a bank *name* to an open
// file, opening lazily and at most once. It is the only place a bank name
// becomes a path, which is why name validation lives here — a name arrives
// from a persona's row, and a row is data, not a path.
//
// There is exactly one registry in a daemon. It holds every bank the daemon
// has been asked to open, but holding one is not authorisation to use it:
// authorisation is a Set, built per binding, and a Set is what a tool sees.
type Registry struct {
	dir string

	mu   sync.Mutex
	open map[string]*Bank
}

// NewRegistry returns a registry rooted at dir (created 0700 on first open).
func NewRegistry(dir string) *Registry {
	return &Registry{dir: dir, open: map[string]*Bank{}}
}

// Dir returns the directory banks live in.
func (r *Registry) Dir() string { return r.dir }

// Get returns the named bank, opening it if this is the first ask. Opening is
// idempotent: two personas naming the same bank share one handle and therefore
// one SQLite connection pool, which is what keeps WAL writers serialized.
func (r *Registry) Get(name string) (*Bank, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.open[name]; ok {
		return b, nil
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return nil, fmt.Errorf("bank dir: %w", err)
	}
	b, err := Open(name, r.Path(name))
	if err != nil {
		return nil, err
	}
	r.open[name] = b
	return b, nil
}

// Path returns the file a bank name resolves to. Callers that have not already
// validated the name should not use the result for anything but a message.
func (r *Registry) Path(name string) string {
	return filepath.Join(r.dir, name+".db")
}

// Exists reports whether a bank's file is already on disk. Distinct from Get,
// which would create it: this is the read a listing wants.
func (r *Registry) Exists(name string) bool {
	if ValidName(name) != nil {
		return false
	}
	_, err := os.Stat(r.Path(name))
	return err == nil
}

// List returns the names of every bank file present on disk, sorted. It reads
// the directory rather than the open map so a bank that exists but has not
// been bound this run is still listed.
func (r *Registry) List() ([]string, error) {
	entries, err := os.ReadDir(r.dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".db")
		if ValidName(name) != nil {
			continue // not something this registry could have written
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// Set resolves a binding — a list of readable bank names and one write name —
// into a usable handle, opening whatever it needs. An empty read list with an
// empty write name yields an empty set, which is the default-deny state and
// not an error.
//
// A write name absent from read is admitted here and added, rather than
// refused: the binding's *intent* is unambiguous (this is my bank), and the
// alternative is a persona that writes somewhere it cannot recall from.
func (r *Registry) Set(read []string, write string) (*Set, error) {
	names := append([]string(nil), read...)
	if write != "" && !slices.Contains(names, write) {
		names = append(names, write)
	}
	banks := make([]*Bank, 0, len(names))
	var writeBank *Bank
	for _, n := range names {
		b, err := r.Get(n)
		if err != nil {
			return nil, err
		}
		banks = append(banks, b)
		if n == write {
			writeBank = b
		}
	}
	return NewSet(banks, writeBank)
}

// Close closes every open bank.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var firstErr error
	for name, b := range r.open {
		if err := b.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("close bank %q: %w", name, err)
		}
		delete(r.open, name)
	}
	return firstErr
}

// MaxNameLen bounds a bank name. A bank name becomes a filename, and a
// filename becomes part of a path, and path length is a budget this daemon
// already spends carefully (a unix socket path has a hard length limit).
const MaxNameLen = 32

// ValidName reports whether name may be a bank. The rule is deliberately
// narrower than "a legal filename": lowercase letters, digits, hyphen and
// underscore, starting alphanumeric. That closes path traversal, absolute
// paths, hidden files, case-collision on case-insensitive filesystems, and
// SQLite's own sidecar suffixes (-wal, -shm) colliding with a real bank, all
// by construction rather than by four separate checks.
func ValidName(name string) error {
	if name == "" {
		return fmt.Errorf("bank name is empty")
	}
	if len(name) > MaxNameLen {
		return fmt.Errorf("bank name %q is longer than %d characters", name, MaxNameLen)
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '-' || r == '_') && i > 0:
		default:
			return fmt.Errorf("bank name %q: only lowercase letters, digits, '-' and '_' are allowed, starting alphanumeric", name)
		}
	}
	// A bank file is <name>.db, so a name ending in SQLite's sidecar suffixes
	// would make "main-wal.db" and "main.db"'s WAL indistinguishable to a
	// human reading the directory. Cheap to forbid, confusing to allow.
	if strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm") {
		return fmt.Errorf("bank name %q ends in a SQLite sidecar suffix", name)
	}
	return nil
}
