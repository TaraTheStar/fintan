// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	pathpkg "path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultIdle is how long a container sits unused before its processes are
// stopped.
const DefaultIdle = 10 * time.Minute

// Key says which container: a person's, for one conversation. Range is the
// person's range of users, which the box keeps beside the person.
type Key struct {
	Person       string
	Conversation string
	Range        int
	// Task is set when the conversation is a run of a task. Such a
	// container has none of its person's kept directory: a run with nobody
	// watching leaves nothing for a later conversation to find, and finds
	// nothing a conversation left. TaskKeeps gives it the task's own
	// directory instead, which its approval said it has.
	Task      int64
	TaskKeeps bool
}

// Manager holds the containers of one box. Its zero value is not usable;
// fill Runner, Box and Image.
type Manager struct {
	Runner Runner
	// Box says which box this is, so that containers on the same account
	// made by another are left alone.
	Box string
	// Image is what every container is made from. The operator names one
	// for everyone.
	Image  string
	Limits Limits
	// Idle is how long a container sits unused before it is stopped. Zero
	// means DefaultIdle.
	Idle time.Duration
	// AtOnce is how many containers may run at once, whoever they belong
	// to. Zero means DefaultAtOnce.
	AtOnce int
	Log    *slog.Logger
	// Open makes the lease a container reaches the network through, and is
	// told what the lease refuses. nil means no container reaches anything.
	Open func(name string, refused func(host string, home bool)) (Lease, error)
	// Allowed, when set, says whether a container may still be used. It is
	// asked once the container is held, so that nothing which waited for it
	// makes a new one for a conversation that ended meanwhile.
	Allowed func(k Key) error

	mu     sync.Mutex
	cells  map[string]*state
	closed bool
	// places are the containers that are running or about to be, queue is
	// who waits for one, in order, and change is closed when either moves.
	places map[string]*place
	queue  []*byte
	change chan struct{}
}

var errClosed = errors.New("the box is shutting down")

// state is one container the Manager has touched since it started.
type state struct {
	// run is held for the length of a command, and by whatever stops or
	// removes the container, so neither happens under a command.
	run sync.Mutex

	// giving is held while what its person has given it is read and put in
	// force, so that the last to do so has read the latest.
	giving sync.Mutex

	mu    sync.Mutex
	timer *time.Timer
	up    bool
	owner string
	// lease is the container's way to the network, opened at its first
	// command and closed when it is removed.
	lease Lease
	// refused is what the lease has turned away since the last command
	// ended.
	refused []Refused
	// trusted is the lease's authority as it was last put in the
	// container, so that it is put there once for each lease.
	trusted string
	// configured is the ssh configuration as it was last put in the
	// container, so that it is written when the keys change.
	configured string
}

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

func (m *Manager) idle() time.Duration {
	if m.Idle > 0 {
		return m.Idle
	}
	return DefaultIdle
}

// Name is the name of a conversation's container. It is made from the box,
// the person and the conversation and shows none of them: a name is seen by
// everything on the account that can list containers.
func (m *Manager) Name(k Key) string {
	sum := sha256.Sum256([]byte(m.Box + "\x00" + k.Person + "\x00" + k.Conversation))
	return "fintan-" + hex.EncodeToString(sum[:8])
}

func (m *Manager) state(name, owner string) (*state, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errClosed
	}
	if m.cells == nil {
		m.cells = map[string]*state{}
	}
	s := m.cells[name]
	if s == nil {
		s = &state{owner: owner}
		m.cells[name] = s
	}
	return s, nil
}

// Run runs one command in a conversation's container, making or starting
// the container first. Commands in one container run one at a time. hosts
// is every host and port the container may reach during it, and may be
// none.
//
// The container has a lease and a forwarder from its first command, with
// nothing on the lease's list, so that a host it tries before any was
// approved is refused by something that can say which host it was.
//
// A container that has written more than its limit is refused with ErrFull
// before anything is run.
func (m *Manager) Run(ctx context.Context, k Key, hosts []string, command string) (Result, error) {
	return m.RunWith(ctx, k, hosts, nil, command)
}

// RunWith is Run for a command that is handed secrets as variables. They
// are set for this command and are gone with it, and their exact values
// are cut from what it printed.
func (m *Manager) RunWith(ctx context.Context, k Key, hosts []string, handed []Var, command string) (Result, error) {
	return m.RunGiven(ctx, k, Given{Hosts: hosts, Vars: handed}, command)
}

// RunGiven runs a command in a container with everything its person has
// given it. Where a login is among that, the container is first made to
// trust the lease's authority, since the lease answers that host's TLS
// itself.
func (m *Manager) RunGiven(ctx context.Context, k Key, g Given, command string) (Result, error) {
	return m.RunGiving(ctx, k, func() (Given, error) { return g, nil }, command)
}

// RunGiving is RunGiven for what may change while the command waits for its
// container. give is asked once the container is ready: what was taken back
// in the meantime is not given again.
func (m *Manager) RunGiving(ctx context.Context, k Key, give func() (Given, error), command string) (Result, error) {
	var res Result
	err := m.in(ctx, k, func(name string, s *state, lease Lease, proxy string) error {
		env := ProxyEnv(proxy)
		g, err := s.give(lease, give)
		if err != nil {
			return err
		}
		handed := g.Vars
		switch {
		case lease != nil:
			if err := m.configureSSH(ctx, name, s, g.Keys); err != nil {
				return err
			}
			if len(g.Logins) > 0 {
				if err := m.trust(ctx, name, s, lease); err != nil {
					return err
				}
				env = append(env, AuthorityEnv()...)
			}
		case len(g.Logins)+len(g.Keys) > 0:
			return errors.New("this box gives its containers no network, so a login cannot be used")
		}
		if err := m.room(ctx, k); err != nil {
			return err
		}
		res, err = m.Runner.Exec(ctx, name, env, handed, command)
		res.Output, err = Cut(res.Output, res.Truncated, handed), cutErr(err, handed)
		if ctx.Err() != nil {
			// The command was stopped, and the container with it.
			m.mark(name, s, false)
		}
		res.Refused = s.takeRefused()
		return err
	})
	return res, err
}

// give asks what the container is given and puts it in force.
func (s *state) give(lease Lease, ask func() (Given, error)) (Given, error) {
	s.giving.Lock()
	defer s.giving.Unlock()
	g, err := ask()
	if err != nil || lease == nil {
		return g, err
	}
	lease.Set(g.reach())
	return g, errors.Join(lease.SetLogins(g.Logins), lease.SetKeys(g.Keys))
}

// in makes a conversation's container ready and runs f with it, holding the
// container for f alone. Whatever f does, the container is running after
// and will be stopped when it has sat idle.
func (m *Manager) in(ctx context.Context, k Key, f func(name string, s *state, lease Lease, proxy string) error) error {
	name := m.Name(k)
	s, err := m.state(name, k.Person)
	if err != nil {
		return err
	}
	leave, err := m.enter(ctx, name, s, WaitForRoom)
	if err != nil {
		return err
	}
	defer leave()
	s.run.Lock()
	defer s.run.Unlock()
	if m.Allowed != nil {
		if err := m.Allowed(k); err != nil {
			return err
		}
	}
	s.rest()

	spec := m.spec(k)
	var lease Lease
	if m.Open != nil {
		if lease, err = m.lease(name, s); err != nil {
			return err
		}
		spec.Socket, spec.Agent = lease.Socket(), lease.Agent()
	}
	proxy, err := m.Runner.Ensure(ctx, spec)
	if err != nil {
		// It may have got as far as starting the container before it
		// failed, at the forwarder beside it. Left running, the container
		// would hold its memory with no place counted for it and nothing
		// set to stop it. Stopping what never started is not an error worth
		// saying over the one being returned.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
		defer cancel()
		_ = m.Runner.Stop(stop, name)
		return err
	}
	m.mark(name, s, true)
	defer s.arm(m.idle(), func() { m.stopIdle(name, s) })
	return f(name, s, lease, proxy)
}

func (m *Manager) spec(k Key) Spec {
	keep := m.KeepName(k.Person)
	if k.Task != 0 {
		keep = ""
		if k.TaskKeeps {
			keep = m.TaskKeepName(k.Person, k.Task)
		}
	}
	return Spec{Name: m.Name(k), Image: m.Image, Person: k.Person, Conversation: k.Conversation, Range: k.Range,
		Limits: m.Limits, Keep: keep}
}

// TaskKeepName is the name of the directory a task's runs share.
func (m *Manager) TaskKeepName(person string, task int64) string {
	sum := sha256.Sum256([]byte(m.Box + "\x00task\x00" + person + "\x00" + strconv.FormatInt(task, 10)))
	return "fintan-" + hex.EncodeToString(sum[:8]) + "-keep"
}

// RemoveTaskKeep deletes the directory a task's runs shared, when the task
// is removed or no longer has one.
func (m *Manager) RemoveTaskKeep(ctx context.Context, person string, task int64) error {
	return m.Runner.RemoveKeep(ctx, m.TaskKeepName(person, task))
}

// KeepName is the name of a person's kept directory. Like a container's it
// shows nothing of whose it is.
func (m *Manager) KeepName(person string) string {
	sum := sha256.Sum256([]byte(m.Box + "\x00keep\x00" + person))
	return "fintan-" + hex.EncodeToString(sum[:8]) + "-keep"
}

// room refuses with ErrFull or ErrKeepFull when the container or its
// person's kept directory holds more than it may.
func (m *Manager) room(ctx context.Context, k Key) error {
	name := m.Name(k)
	if m.Limits.Disk > 0 {
		n, err := m.Runner.Written(ctx, name)
		if errors.Is(err, ErrSlow) {
			// What cannot be measured in time is not let grow unmeasured,
			// and the refusal says what ends it, as a full one does.
			return fmt.Errorf("%w: it holds more than can be measured in the time a command may wait. Ending the conversation removes it", ErrFull)
		}
		if err != nil {
			return err
		}
		if n > m.Limits.Disk {
			return fmt.Errorf("%w: it has written %s and may hold %s. Ending the conversation removes it",
				ErrFull, Bytes(n), Bytes(m.Limits.Disk))
		}
	}
	if keep := m.spec(k).Keep; m.Limits.Kept > 0 && keep != "" {
		n, err := m.Runner.Kept(ctx, keep)
		if errors.Is(err, ErrSlow) {
			return fmt.Errorf("%w: it holds more files than can be counted in the time a command may wait. Your person can delete files from it, or empty it, in the page",
				ErrKeepFull)
		}
		if err != nil {
			return err
		}
		if n > m.Limits.Kept {
			return fmt.Errorf("%w: it holds %s and may hold %s. Your person can delete files from it, or empty it, in the page",
				ErrKeepFull, Bytes(n), Bytes(m.Limits.Kept))
		}
	}
	return nil
}

// filesShown is how many folders a listing holds, and how many files.
const filesShown = 500

// noFolder is the exit code of listing a folder that is not there.
const noFolder = 4

// ErrNoFolder is returned for a folder that is not in the container.
var ErrNoFolder = errors.New("that folder is not there")

// Listing is what one folder holds, and nothing of what its folders hold: a
// repository or a tree of packages is thousands of files, and listed whole
// it would bury the few its person is looking for.
type Listing struct {
	// Entries has the folders first, by name, and then the files, newest
	// first and by name where they are of one age.
	Entries []File
	// More says the folder holds more than is here.
	More bool
}

// listCommand lists a folder. The folder is quoted, so nothing in its name
// is read by the shell.
func listCommand(folder string) string {
	at, most := quote(folder), strconv.Itoa(filesShown+1)
	find := func(kind string) string {
		return "find " + at + " -xdev -mindepth 1 -maxdepth 1 -type " + kind + " -exec stat -c '" + kind + " %s %Y %n' {} + 2>/dev/null"
	}
	return "[ -d " + at + " ] || exit " + strconv.Itoa(noFolder) + "\n" +
		find("d") + " | sort -k4 | head -n " + most + "\n" +
		find("f") + " | sort -k3,3nr -k4 | head -n " + most
}

// Files lists one folder of a conversation's container: the directory
// commands start in, its person's kept directory, or a folder in either.
func (m *Manager) Files(ctx context.Context, k Key, folder string) (Listing, error) {
	if err := CheckFolder(folder); err != nil {
		return Listing{}, err
	}
	var out Listing
	err := m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		res, err := m.Runner.Exec(ctx, name, nil, nil, listCommand(folder))
		if err != nil {
			return err
		}
		if res.ExitCode == noFolder {
			return ErrNoFolder
		}
		out = readListing(folder, res)
		return nil
	})
	return out, err
}

func readListing(folder string, res Result) Listing {
	lines := strings.Split(res.Output, "\n")
	out := Listing{More: res.Truncated}
	if res.Truncated {
		lines = lines[:len(lines)-1] // cut somewhere in a name
	}
	var folders, files []File
	for _, line := range lines {
		f := strings.SplitN(line, " ", 4)
		if len(f) != 4 {
			continue
		}
		size, err1 := strconv.ParseInt(f[1], 10, 64)
		mod, err2 := strconv.ParseInt(f[2], 10, 64)
		// A line that does not read as something in this folder is the rest
		// of a name with a line break in it; what has such a name is left
		// out.
		if err1 != nil || err2 != nil || CheckPath(f[3]) != nil || pathpkg.Dir(f[3]) != folder {
			continue
		}
		switch f[0] {
		case "d":
			folders = append(folders, File{Path: f[3], Modified: mod, Folder: true})
		case "f":
			files = append(files, File{Path: f[3], Size: size, Modified: mod})
		}
	}
	if len(folders) > filesShown {
		folders, out.More = folders[:filesShown], true
	}
	if len(files) > filesShown {
		files, out.More = files[:filesShown], true
	}
	out.Entries = append(folders, files...)
	return out
}

// CheckFolder refuses a path that is neither of the two directories a
// person is shown nor in one.
func CheckFolder(path string) error {
	if path == WorkPath || path == KeepPath {
		return nil
	}
	return CheckPath(path)
}

// CheckPath refuses a path that is not a file under the directory commands
// start in or the kept directory. The container is the only thing a path is
// ever read in, so this keeps nothing of the host safe that was not already;
// it keeps what a person is offered to what the page says it offers.
func CheckPath(path string) error {
	if strings.ContainsAny(path, "\x00\n\r") || len(path) > 1024 {
		return fmt.Errorf("that is not a file's path")
	}
	clean := pathpkg.Clean(path)
	if clean != path || !strings.HasPrefix(path, WorkPath+"/") && !strings.HasPrefix(path, KeepPath+"/") {
		return fmt.Errorf("a file is under %s or %s", WorkPath, KeepPath)
	}
	return nil
}

// Put writes a file into a conversation's container.
func (m *Manager) Put(ctx context.Context, k Key, path string, r io.Reader) error {
	if err := CheckPath(path); err != nil {
		return err
	}
	return m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		if err := m.room(ctx, k); err != nil {
			return err
		}
		return m.Runner.Put(ctx, name, path, r)
	})
}

// Get writes a file of a conversation's container out.
func (m *Manager) Get(ctx context.Context, k Key, path string, w io.Writer) error {
	if err := CheckPath(path); err != nil {
		return err
	}
	return m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		return m.Runner.Get(ctx, name, path, w)
	})
}

// ErrFileTooLarge refuses a file larger than its reader takes.
var ErrFileTooLarge = errors.New("that file is too large")

// GetInside reads a file of a conversation's container, for something that
// takes no more than most bytes. Unlike Get, which is for its person, it
// refuses a link that leads out of where a person is shown files.
func (m *Manager) GetInside(ctx context.Context, k Key, path string, most int64) ([]byte, error) {
	if err := CheckPath(path); err != nil {
		return nil, err
	}
	// The container is asked for one byte too many, which tells a file that
	// fits from one that was cut. What is kept is bounded here as well,
	// since the programs that answer are the container's own.
	out := &upTo{most: most}
	err := m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		return m.Runner.GetInside(ctx, name, path, most+1, out)
	})
	if out.over {
		return nil, ErrFileTooLarge
	}
	if err != nil {
		return nil, err
	}
	return out.buf.Bytes(), nil
}

// upTo keeps what is written to it and fails past most bytes, which ends
// whatever is writing.
type upTo struct {
	buf  bytes.Buffer
	most int64
	over bool
}

func (u *upTo) Write(b []byte) (int, error) {
	if int64(u.buf.Len()+len(b)) > u.most {
		u.over = true
		return 0, ErrFileTooLarge
	}
	return u.buf.Write(b)
}

// GetFolder writes a folder of a conversation's container out, as one
// compressed archive.
func (m *Manager) GetFolder(ctx context.Context, k Key, path string, w io.Writer) error {
	if err := CheckFolder(path); err != nil {
		return err
	}
	return m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		return m.Runner.GetFolder(ctx, name, path, w)
	})
}

// Delete removes one file from a person's kept directory, through one of
// their conversations' containers. It works when the directory is full,
// which is when it is needed.
func (m *Manager) Delete(ctx context.Context, k Key, path string) error {
	return m.delete(ctx, k, path, m.Runner.Delete)
}

// DeleteFolder removes one folder from a person's kept directory, and
// everything in it. The directory itself is not one of its folders.
func (m *Manager) DeleteFolder(ctx context.Context, k Key, path string) error {
	return m.delete(ctx, k, path, m.Runner.DeleteFolder)
}

func (m *Manager) delete(ctx context.Context, k Key, path string, from func(ctx context.Context, name, path string) error) error {
	if err := CheckPath(path); err != nil {
		return err
	}
	if !strings.HasPrefix(path, KeepPath+"/") {
		return fmt.Errorf("only what is in the kept directory is deleted from the page; the rest goes with its conversation")
	}
	return m.in(ctx, k, func(name string, _ *state, _ Lease, _ string) error {
		return from(ctx, name, path)
	})
}

// EmptyKeep deletes everything in a person's kept directory.
func (m *Manager) EmptyKeep(ctx context.Context, person string, usersRange int) error {
	return m.Runner.EmptyKeep(ctx, Spec{Image: m.Image, Person: person, Range: usersRange, Keep: m.KeepName(person)})
}

// lease returns the container's lease, opening it the first time.
func (m *Manager) lease(name string, s *state) (Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lease != nil {
		if s.lease.Alive() {
			return s.lease, nil
		}
		// Its sockets are gone, so nothing in the container reaches it.
		s.lease.Close()
		s.lease = nil
	}
	lease, err := m.Open(name, func(host string, home bool) { s.noteRefused(host, home) })
	if err != nil {
		return nil, fmt.Errorf("open the container's way to the network: %w", err)
	}
	s.lease = lease
	return lease, nil
}

// SetHosts changes what a conversation's container may reach, at once, for
// a command that is already running as for the next. A container with no
// lease yet is given its hosts when its next command runs.
func (m *Manager) SetHosts(k Key, hosts []string) {
	m.SetGiven(k, Given{Hosts: hosts})
}

// SetGiven changes the hosts a container reaches, and the logins and keys
// used for it, at once. A login taken away stops in the middle of whatever was
// using it.
func (m *Manager) SetGiven(k Key, g Given) { m.Regive(k, func() Given { return g }) }

// Regive is SetGiven for what may be changing as it is read.
func (m *Manager) Regive(k Key, give func() Given) {
	m.mu.Lock()
	s := m.cells[m.Name(k)]
	m.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	lease := s.lease
	s.mu.Unlock()
	if lease != nil {
		if _, err := s.give(lease, func() (Given, error) { return give(), nil }); err != nil {
			m.log().Warn("could not change the logins or keys a container is given", "err", err)
		}
	}
}

// AuthorityPath is where a lease's authority is put in its container.
// Alpine gathers what is under this directory into the system's roots
// whenever they are rebuilt, so installing a package later does not lose
// it.
const AuthorityPath = "/usr/local/share/ca-certificates/fintan-container.crt"

// systemRoots is the file most programs read their roots from.
const systemRoots = "/etc/ssl/certs/ca-certificates.crt"

// trustScript puts the authority into the system's roots, between two
// marks, replacing what an earlier lease left there. An authority from a
// lease that has closed is no use to anybody: its key was never written
// down.
const trustScript = `set -e
r=` + systemRoots + `
mkdir -p "$(dirname "$r")"
touch "$r"
{ sed '/^# fintan-container-begin$/,/^# fintan-container-end$/d' "$r"; echo '# fintan-container-begin'; cat ` + AuthorityPath + `; echo '# fintan-container-end'; } > "$r.fintan"
mv "$r.fintan" "$r"`

// AuthorityEnv points the programs that keep roots of their own, or read
// them from a variable first, at the roots the authority is in.
func AuthorityEnv() []string {
	return []string{
		"SSL_CERT_FILE=" + systemRoots,
		"CURL_CA_BUNDLE=" + systemRoots,
		"GIT_SSL_CAINFO=" + systemRoots,
		"REQUESTS_CA_BUNDLE=" + systemRoots,
		"PIP_CERT=" + systemRoots,
		"NODE_EXTRA_CA_CERTS=" + AuthorityPath,
	}
}

// trust makes a container trust its lease's authority, once for each
// lease: a daemon that restarts opens a new lease with a new authority,
// and the container left from before has the old one.
func (m *Manager) trust(ctx context.Context, name string, s *state, lease Lease) error {
	pem, err := lease.Authority()
	if err != nil {
		return fmt.Errorf("make the container's certificate authority: %w", err)
	}
	s.mu.Lock()
	done := s.trusted == string(pem)
	s.mu.Unlock()
	if done {
		return nil
	}
	if err := m.Runner.Put(ctx, name, AuthorityPath, bytes.NewReader(pem)); err != nil {
		return fmt.Errorf("give the container its certificate authority: %w", err)
	}
	res, err := m.Runner.Exec(ctx, name, nil, nil, trustScript)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("the container could not be made to trust its certificate authority: %s", strings.TrimSpace(res.Output))
	}
	s.mu.Lock()
	s.trusted = string(pem)
	s.mu.Unlock()
	return nil
}

// refusedKept bounds what is remembered between commands, against a
// container that asks for a new host in a loop.
const refusedKept = 32

func (s *state) noteRefused(host string, home bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.refused {
		if r.Host == host {
			return
		}
	}
	if len(s.refused) < refusedKept {
		s.refused = append(s.refused, Refused{Host: host, Home: home})
	}
}

func (s *state) takeRefused() []Refused {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.refused
	s.refused = nil
	return out
}

// unlease closes the container's lease, which ends its reach.
func (s *state) unlease() {
	s.mu.Lock()
	lease := s.lease
	s.lease = nil
	s.mu.Unlock()
	if lease != nil {
		lease.Close()
	}
}

// stopIdle stops a container nothing has used for a while. One that is in
// use by then is left: its command arms the timer again when it ends.
func (m *Manager) stopIdle(name string, s *state) {
	if !s.run.TryLock() {
		return
	}
	defer s.run.Unlock()
	if !s.isUp() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), stepTimeout)
	defer cancel()
	if err := m.Runner.Stop(ctx, name); err != nil {
		m.log().Warn("could not stop an idle container", "container", name, "err", err)
		return
	}
	m.mark(name, s, false)
}

// Remove deletes a conversation's container and everything in it. It waits
// for a command that is running, so whoever ends a conversation stops its
// turn first.
func (m *Manager) Remove(ctx context.Context, k Key) error {
	name := m.Name(k)
	m.mu.Lock()
	s := m.cells[name]
	delete(m.cells, name)
	m.mu.Unlock()
	if s != nil {
		// The lease goes first, so a command still running loses its reach
		// before it loses its container.
		s.unlease()
		s.run.Lock()
		defer s.run.Unlock()
		s.rest()
	}
	if err := m.Runner.Remove(ctx, name); err != nil {
		return err
	}
	if s != nil {
		m.mark(name, s, false)
	}
	return nil
}

// RemoveUnused removes a conversation's container if unused still says so
// once no command can be running in it, and then calls removed, before any
// command waiting for it goes on. The conversation's next command makes
// another.
func (m *Manager) RemoveUnused(ctx context.Context, k Key, unused func() bool, removed func() error) error {
	name := m.Name(k)
	s, err := m.state(name, k.Person)
	if err != nil {
		return err
	}
	s.run.Lock()
	defer s.run.Unlock()
	if !unused() {
		return nil
	}
	s.rest()
	s.unlease()
	if err := m.Runner.Remove(ctx, name); err != nil {
		return err
	}
	m.mark(name, s, false)
	// What was written in the old one is not in the next.
	s.trusted, s.configured = "", ""
	return removed()
}

// StopPerson stops every running container of one person and keeps their
// files. It is what taking containers back from somebody does at once.
func (m *Manager) StopPerson(ctx context.Context, person string) {
	m.mu.Lock()
	var names []string
	var states []*state
	for name, s := range m.cells {
		if s.owner == person {
			names, states = append(names, name), append(states, s)
		}
	}
	m.mu.Unlock()
	for i, s := range states {
		s.run.Lock()
		s.rest()
		if s.isUp() {
			if err := m.Runner.Stop(ctx, names[i]); err != nil {
				m.log().Warn("could not stop a container", "container", names[i], "err", err)
			} else {
				m.mark(names[i], s, false)
			}
		}
		s.run.Unlock()
	}
}

// Sweep deals with what an earlier daemon left on the machine, and is run
// once when the box starts. A daemon that died left its containers running,
// since each lives apart from the process that made it. One whose
// conversation is still open is stopped, with its files kept, as an idle one
// would have been. Every other is removed: its conversation ended or was
// deleted while nothing was there to remove it.
func (m *Manager) Sweep(ctx context.Context, open func(person, conversation string) bool) error {
	infos, err := m.Runner.List(ctx)
	if err != nil {
		return err
	}
	for _, in := range infos {
		s := m.claim(in.Name, in.Person)
		if s == nil {
			continue
		}
		keep := in.Conversation != "" && open(in.Person, in.Conversation)
		switch {
		case !keep:
			if err := m.Runner.Remove(ctx, in.Name); err != nil {
				m.log().Warn("could not remove a container left behind", "container", in.Name, "err", err)
			}
		case in.Running:
			if err := m.Runner.Stop(ctx, in.Name); err != nil {
				m.log().Warn("could not stop a container left running", "container", in.Name, "err", err)
			}
		}
		if !keep {
			m.mu.Lock()
			delete(m.cells, in.Name)
			m.mu.Unlock()
		}
		s.run.Unlock()
	}
	return nil
}

// claim takes a container this Manager has not used, with its commands held
// back until the caller unlocks run. It answers nil for one that is in use:
// a sweep can come after conversations have begun, and what they have made
// is not left behind.
func (m *Manager) claim(name, owner string) *state {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cells[name] != nil {
		return nil
	}
	if m.cells == nil {
		m.cells = map[string]*state{}
	}
	s := &state{owner: owner}
	s.run.Lock()
	m.cells[name] = s
	return s
}

// Close stops every container that is running and refuses further commands.
// Their files stay, for the conversations that are still open.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.moved()
	cells := m.cells
	m.cells = nil
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), stepTimeout)
	defer cancel()
	for name, s := range cells {
		s.run.Lock()
		s.rest()
		if s.isUp() {
			if err := m.Runner.Stop(ctx, name); err != nil {
				m.log().Warn("could not stop a container on the way down", "container", name, "err", err)
			}
			s.set(false)
		}
		s.run.Unlock()
		s.unlease()
	}
}

func (s *state) set(up bool) {
	s.mu.Lock()
	s.up = up
	s.mu.Unlock()
}

func (s *state) isUp() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.up
}

// rest cancels the idle timer.
func (s *state) rest() {
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
}

func (s *state) arm(d time.Duration, f func()) {
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(d, f)
	s.mu.Unlock()
}

// Bytes writes a size the way a person reads one.
func Bytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
