// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cell runs a persona's commands inside a container. Nothing a
// persona runs, runs on the host: there is no shell in the daemon's own
// process or account, and this package is the only way a command is run at
// all.
//
// A container lasts as long as the conversation it belongs to. It is made
// the first time the persona runs something, each command after that is run
// in the same one, its processes are stopped while it sits idle with its
// files kept, and it is removed when the conversation ends or has long been
// left alone.
//
// Two layers. A Runner makes, starts, stops and removes containers and runs
// one command in one; Podman is the Runner that drives podman on this
// machine. A Manager sits above it and holds what is fintan's own: which
// conversation has which container, one command at a time in each, stopping
// the idle ones, and removing what a daemon that died left behind. Everything
// above this package talks to the Manager, so whatever starts podman can
// move to another process and nothing above the Runner changes.
package cell

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// RangeSize is how many users and groups each person's containers are given.
// A person's containers run as host users no other person's do, so one that
// is escaped owns nothing of anybody else's, and nothing of the account that
// holds podman. An ordinary account is given 65536 to hand out, which is
// sixteen people at this size. What it costs: ids above this do not exist
// inside a container, so a package that wants one of the high ids fails.
const RangeSize = 4096

// Spec is everything needed to make one container. It is a plain value, so
// the arguments built from it can be tested against literals with no
// container in sight.
type Spec struct {
	// Name names the container, and its network with "-net" added.
	Name string
	// Image is what it is made from.
	Image string
	// Person and Conversation say whose it is. They ride on the container as
	// labels, which is how a daemon that has just started learns what a dead
	// one left.
	Person       string
	Conversation string
	// Range is which of the account's ranges of users its person has, from
	// zero.
	Range int
	// Limits are what the operator lets one container use.
	Limits Limits
	// Keep names the volume that is its person's kept directory, mounted
	// at /keep. Empty means it has none.
	Keep string
	// Socket is the socket of the lease this container reaches the network
	// through, on the host. Empty means it reaches nothing and has no
	// forwarder.
	Socket string
	// Agent is the directory, on the host, of the SSH agent that signs for
	// this container. It is mounted when the container is made, whether or
	// not it has a key to sign with yet, since nothing can be mounted into
	// one later. Empty means there is none.
	Agent string
}

// Limits are the operator's ceilings on one container. Zero leaves a limit
// off.
type Limits struct {
	// Memory is in bytes. Swap is not added to it.
	Memory int64
	// Processes is how many may exist at once.
	Processes int
	// CPUs is how many processors' worth of time it may use.
	CPUs float64
	// Disk is how many bytes it may have written before its next command is
	// refused. Nothing stops one command going past it: the storage most
	// machines have offers no limit that would.
	Disk int64
	// Kept is how many bytes its person's kept directory may hold before
	// the next command is refused, measured the same way and with the same
	// gap.
	Kept int64
}

// Result is what one command did.
type Result struct {
	// Output is what it wrote, standard output and error together.
	Output string
	// Truncated says Output is only the start of what was written.
	Truncated bool
	// ExitCode is its exit status, or -1 when it was stopped.
	ExitCode int
	// Refused is each host the container asked for and did not get since
	// its last command ended, once each, in the order first asked.
	Refused []Refused
}

// Refused is one host a container asked to reach and was not let.
type Refused struct {
	// Host is the host and port.
	Host string
	// Home says the host was given and is on the home network or this
	// machine, which no approval of a person's opens. Otherwise it is a
	// host the container was not given.
	Home bool
}

// Lease is a container's way to the network: a socket on the host that
// answers for a list of hosts, which can be changed while it is open.
// Closing it takes the reach away.
type Lease interface {
	Socket() string
	Set(hosts []string)
	// SetLogins replaces the logins the lease uses on the container's
	// behalf, each for one host.
	SetLogins(logins []Login) error
	// Authority is the certificate, in PEM, that the lease answers TLS
	// with for a host it has a login for. The container has to trust it.
	Authority() ([]byte, error)
	// SetKeys replaces the SSH keys the lease signs with on the
	// container's behalf, each for one host.
	SetKeys(keys []SSHKey) error
	// Agent is the directory its SSH agent listens in.
	Agent() string
	// Alive reports whether its sockets are still there. They are not once
	// the process that starts containers has ended, where that is another.
	Alive() bool
	Close() error
}

// SSHKey is an SSH key used for one user at one host on a container's
// behalf. The lease signs with it, outside the container.
type SSHKey struct {
	// Host is the host and port it signs in to, and User who as.
	Host, User string
	// Name is what the secret is called.
	Name string
	// Public is its public half and HostKey the key the host must prove
	// itself with.
	Public, HostKey ssh.PublicKey
	// Signer opens the key, each time it is to sign.
	Signer func() (ssh.Signer, error)
}

// Login is a credential used for one host on a container's behalf, by the
// lease and outside the container, so that what runs there signs in
// without holding it. Value and Certificate are asked each time they are
// needed and what they return is never kept.
type Login struct {
	// Host is the host and port the login is for, and the only place it
	// is ever sent.
	Host string
	// Name is what the secret is called.
	Name string
	// Header is the header it is sent in, and Value what that is set to.
	Header string
	Value  func() (string, error)
	// Certificate, when set, is presented to the host as the client's.
	Certificate func() (*tls.Certificate, error)
}

// Given is everything a command's container has been given by its person:
// the hosts it reaches, the secrets it is handed, and the logins used for
// it that it never holds.
type Given struct {
	Hosts  []string
	Vars   []Var
	Logins []Login
	Keys   []SSHKey
}

// reach is every host the lease has to permit: those given, and the host
// of each login and key, which is no use if it cannot be reached.
func (g Given) reach() []string {
	out := slices.Clone(g.Hosts)
	add := func(host string) {
		if !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	for _, l := range g.Logins {
		add(l.Host)
	}
	for _, k := range g.Keys {
		add(k.Host)
	}
	return out
}

// Info is one container, or one network left without its container, found
// on the machine.
type Info struct {
	Name         string
	Person       string
	Conversation string
	Running      bool
}

// Var is a secret handed to one command as an environment variable. Its
// value is written to the command's standard input and nowhere else: not to
// an argument, which every process on the machine can list, and not to the
// container's configuration, which outlives the command.
type Var struct {
	Name  string
	Value string
}

// quote makes text one word of a shell command, with nothing in it read.
func quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// ValidVarName reports whether name can be a variable a secret is handed
// over under. It is written into shell source unquoted, so it is a bare
// identifier or it is refused.
func ValidVarName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// preamble is the shell source that sets vars, which a command reads from
// its standard input before anything else. A value is arbitrary bytes, so
// it is single-quoted, inside which a shell reads nothing; the quote itself
// is closed, escaped and reopened. A name that is no identifier is an
// error and never reaches the text.
func preamble(vars []Var) (string, error) {
	var b strings.Builder
	for _, v := range vars {
		if !ValidVarName(v.Name) {
			return "", fmt.Errorf("%q cannot name a variable", v.Name)
		}
		if strings.ContainsRune(v.Value, 0) {
			return "", fmt.Errorf("the secret %s holds a byte no variable can", v.Name)
		}
		b.WriteString("export " + v.Name + "=" + quote(v.Value) + "\n")
	}
	return b.String(), nil
}

// cutShortest is the shortest value Cut looks for. A shorter one would be
// found by chance all through ordinary output.
const cutShortest = 4

// Cut replaces each exact occurrence of a handed-over value in what a
// command printed with the name it was handed over under. It is for
// accidents, a tool that echoes its token in an error. Code that encodes a
// value or splits it gets past, and nothing here claims otherwise.
//
// cutOff says the output was cut short: a value the cut landed inside is
// then only there in part, and that part goes too.
func Cut(output string, cutOff bool, vars []Var) string {
	// Longest first, so that one value inside another does not leave the
	// rest of the longer showing.
	sorted := slices.Clone(vars)
	slices.SortFunc(sorted, func(a, b Var) int { return len(b.Value) - len(a.Value) })
	for _, v := range sorted {
		if len(v.Value) < cutShortest {
			continue
		}
		mark := "[secret " + v.Name + "]"
		output = strings.ReplaceAll(output, v.Value, mark)
		if !cutOff {
			continue
		}
		for n := len(v.Value) - 1; n >= cutShortest; n-- {
			if strings.HasSuffix(output, v.Value[:n]) {
				output = output[:len(output)-n] + mark
				break
			}
		}
	}
	return output
}

// cutError is an error whose words had handed-over values cut from them.
type cutError struct {
	error
	said string
}

func (e cutError) Error() string { return e.said }
func (e cutError) Unwrap() error { return e.error }

// cutErr is Cut for the words of an error, which can quote what a command
// printed, and part of it.
func cutErr(err error, vars []Var) error {
	if err == nil || len(vars) == 0 {
		return err
	}
	return cutError{err, Cut(err.Error(), true, vars)}
}

// Runner is whatever holds podman. A non-zero exit is a Result, not an
// error: an error means the container could not be made or the command could
// not be run at all.
type Runner interface {
	// Ensure makes the container if there is none by that name and starts
	// it if it is stopped. When the spec names a socket it does the same
	// for the forwarder beside it, and answers with the proxy address a
	// command is to be given; otherwise with none.
	Ensure(ctx context.Context, spec Spec) (proxy string, err error)
	// Exec runs one command in a running container. env is given to that
	// command alone. When ctx ends first, everything running in the
	// container is stopped, and the container with it; its files stay.
	// handed is set for that command alone and reaches it over its
	// standard input.
	Exec(ctx context.Context, name string, env []string, handed []Var, command string) (Result, error)
	// Stop ends every process in the container, and its forwarder, and
	// keeps its files.
	Stop(ctx context.Context, name string) error
	// Remove deletes the container, its files, its forwarder and its
	// network. Removing
	// what is not there is not an error.
	Remove(ctx context.Context, name string) error
	// Put writes a file in a running container, making the directory it
	// goes in. Get writes a file's bytes out. Both happen inside the
	// container, as its own user: the account that runs podman cannot read
	// a person's files where they lie on the host.
	Put(ctx context.Context, name, path string, r io.Reader) error
	Get(ctx context.Context, name, path string, w io.Writer) error
	// GetInside writes out up to most bytes of a file, and refuses one that
	// a link leads to outside the directories a person is shown.
	GetInside(ctx context.Context, name, path string, most int64, w io.Writer) error
	// GetFolder writes a folder out as a gzipped tar archive, with the
	// folder itself at its top.
	GetFolder(ctx context.Context, name, path string, w io.Writer) error
	// Delete removes one file in a running container.
	Delete(ctx context.Context, name, path string) error
	// DeleteFolder removes a folder in a running container, and everything
	// in it.
	DeleteFolder(ctx context.Context, name, path string) error
	// RemoveKeep deletes a kept directory. Removing one that is not there
	// is not an error.
	RemoveKeep(ctx context.Context, keep string) error
	// EmptyKeep deletes everything in the kept directory the spec names.
	EmptyKeep(ctx context.Context, spec Spec) error
	// List names every container and leftover network this box made.
	List(ctx context.Context) ([]Info, error)
	// Written is how many bytes the container has written over its image.
	Written(ctx context.Context, name string) (int64, error)
	// Kept is how many bytes a kept directory holds.
	Kept(ctx context.Context, keep string) (int64, error)
	// Ranges is how many people's ranges of users the account has room for.
	Ranges(ctx context.Context) (int, error)
}

// ErrFull refuses a command in a container that has written more than its
// operator allows.
// ErrKeepFull refuses a command while its person's kept directory holds
// more than it may.
var ErrKeepFull = errors.New("your person's kept directory is full")

var ErrFull = errors.New("this conversation's container is full")

// ErrNoRange refuses a person whose range is past what the account holds.
var ErrNoRange = errors.New("the account that runs containers has no range of users left for another person")

func (s Spec) validate() error {
	switch {
	case s.Name == "":
		return errors.New("a container needs a name")
	case s.Image == "":
		return errors.New("a container needs an image")
	case s.Range < 0:
		return fmt.Errorf("range %d is not a range", s.Range)
	}
	return nil
}

// File is one file or folder in a container, as its person is shown it.
type File struct {
	// Path is where it is, under /work or /keep.
	Path string
	Size int64
	// Modified is when it was last written, in seconds since 1970.
	Modified int64
	// Folder says it is a folder. Size is then zero: what it holds is not
	// added up.
	Folder bool
}
