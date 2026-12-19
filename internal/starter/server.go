// SPDX-License-Identifier: AGPL-3.0-or-later

// Package starter is the process that starts containers when it is apart
// from the daemon, and the daemon's side of asking it.
//
// The daemon faces people's browsers and fetches web pages at a model's
// word. Whoever holds podman can have any file of its account's mounted in
// a container of their choosing, so the daemon does not hold it: a second
// process does, under an account that owns nothing but containers, and the
// daemon asks it over a socket.
//
// What makes that worth doing is how little can be asked. There is no
// request that carries a podman argument, a path on the host, an image or a
// limit. A request names a container in the one form fintan's names have,
// and the rest is this process's own configuration. A daemon that has been
// taken over can do to containers what the daemon does, and nothing else
// with this account.
package starter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/egress"
)

// Server starts containers for one daemon.
type Server struct {
	// Runner is what starts them.
	Runner cell.Runner
	// Image and Limits are what every container is made with. They are this
	// process's own and a request cannot say otherwise.
	Image  string
	Limits cell.Limits
	// AtOnce is how many containers may run at once. The daemon keeps to it
	// by stopping idle ones; this holds it to that. Zero means
	// cell.DefaultAtOnce.
	AtOnce int
	// Sockets is the directory the containers' sockets are made in. It is
	// this account's alone.
	Sockets string
	// Allow says which users on this machine may ask.
	Allow func(uid uint32) bool
	Log   *slog.Logger

	mu    sync.Mutex
	ends  map[string]*egress.Endpoint
	execs map[string]context.CancelFunc

	// up is the containers started through here and not known to have
	// stopped, true while one is being started.
	upMu sync.Mutex
	up   map[string]bool
}

// room takes one of the places for running containers, and refuses when
// there is none.
func (s *Server) room(ctx context.Context, name string) error {
	most := s.AtOnce
	if most <= 0 {
		most = cell.DefaultAtOnce
	}
	s.upMu.Lock()
	defer s.upMu.Unlock()
	if _, has := s.up[name]; !has && len(s.up) >= most {
		// One can have stopped without being asked to, by itself or with a
		// command that was cut short.
		infos, err := s.Runner.List(ctx)
		if err != nil {
			return err
		}
		running := map[string]bool{}
		for _, in := range infos {
			running[in.Name] = in.Running
		}
		for n, starting := range s.up {
			if !starting && !running[n] {
				delete(s.up, n)
			}
		}
		if len(s.up) >= most {
			return fmt.Errorf("%d containers are running, which is as many as may at once", len(s.up))
		}
	}
	if s.up == nil {
		s.up = map[string]bool{}
	}
	s.up[name] = true
	return nil
}

// started settles a place once its container is up, and gives it back when
// it is not.
func (s *Server) started(name string, up bool) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	if up {
		s.up[name] = false
	} else {
		delete(s.up, name)
	}
}

func (s *Server) stop(ctx context.Context, name string) error {
	err := s.Runner.Stop(ctx, name)
	if err == nil {
		s.started(name, false)
	}
	return err
}

func (s *Server) remove(ctx context.Context, name string) error {
	err := s.Runner.Remove(ctx, name)
	if err == nil {
		s.started(name, false)
	}
	return err
}

// maxRequest bounds what one request may say, a file's bytes apart. A
// command and what it is handed are limited well under it where they are
// written.
const maxRequest = 4 << 20

// The forms a request's words have to take. They are the forms the daemon
// makes, so anything else is not from it.
var (
	nameForm  = regexp.MustCompile(`^fintan-[0-9a-f]{16}$`)
	keepForm  = regexp.MustCompile(`^fintan-[0-9a-f]{16}-keep$`)
	idForm    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	envForm   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}=[^\x00\n]*$`)
	tokenForm = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// maxRange is past any range an account is given. It keeps the arithmetic
// on a range small; whether there is such a range is the Runner's to say.
const maxRange = 1 << 16

func checkName(name string) error {
	if !nameForm.MatchString(name) {
		return errors.New("that is not the name of a container of fintan's")
	}
	return nil
}

func checkKeep(keep string) error {
	if !keepForm.MatchString(keep) {
		return errors.New("that is not the name of a kept directory of fintan's")
	}
	return nil
}

func checkRange(n int) error {
	if n < 0 || n > maxRange {
		return errors.New("that is not a range of users")
	}
	return nil
}

// checkPath takes a file where a person is shown files, and the few the
// manager writes to set a container up. All of them are inside a container,
// where no path leads out; this keeps a request to what it is for.
func checkPath(path string) error {
	if cell.CheckPath(path) == nil || cell.SetupPath(path) {
		return nil
	}
	return errors.New("that is not a file fintan puts in a container or takes out of one")
}

// The requests. Each is named by its path and is a POST.
type (
	ensureRequest struct {
		Name         string `json:"name"`
		Person       string `json:"person"`
		Conversation string `json:"conversation"`
		Range        int    `json:"range"`
		Keep         string `json:"keep,omitempty"`
		// Reach asks for the forwarder, on the sockets opened for this
		// container with a listen request.
		Reach bool `json:"reach"`
	}
	ensureAnswer struct {
		Proxy string `json:"proxy"`
	}
	execRequest struct {
		// ID names the request, so that it can be stopped by another.
		ID      string     `json:"id"`
		Name    string     `json:"name"`
		Env     []string   `json:"env,omitempty"`
		Handed  []cell.Var `json:"handed,omitempty"`
		Command string     `json:"command"`
	}
	nameRequest struct {
		Name string `json:"name"`
		Path string `json:"path,omitempty"`
		// Most is how many bytes of a file are wanted, where that is asked.
		Most int64 `json:"most,omitempty"`
	}
	keepRequest struct {
		Keep  string `json:"keep"`
		Range int    `json:"range"`
	}
	listenAnswer struct {
		Socket string `json:"socket,omitempty"`
		Agent  string `json:"agent,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	failure struct {
		Error string `json:"error"`
		// Kind names an error the daemon treats in some way of its own.
		Kind string `json:"kind,omitempty"`
	}
)

// kindNoRange is cell.ErrNoRange on its way over the socket.
const kindNoRange = "no-range"

// errorTrailer carries a failure that came after a file had begun to flow.
const errorTrailer = "Fintan-Error"

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// ListenAt makes the socket the daemon asks on. Anybody may connect to it,
// and who they are is asked of the kernel when they do: a socket open to
// one group would need the two accounts to share one.
func ListenAt(path string) (net.Listener, error) {
	// One that answers belongs to another starter that is running.
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("something is already answering at %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("clear the socket the daemon asks on: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen for the daemon: %w", err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return nil, fmt.Errorf("open the socket the daemon asks on: %w", err)
	}
	return ln, nil
}

// Serve answers until ctx ends. It begins by stopping what an earlier one
// left running: the sockets those containers hold are gone, and each is
// started again on new ones by the next command in it.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if err := s.stopAll(ctx); err != nil {
		ln.Close()
		return err
	}
	srv := &http.Server{
		Handler:     s.handler(),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(&known{Listener: ln, allow: s.Allow, log: s.log()})
	s.mu.Lock()
	ends := s.ends
	s.ends = nil
	s.mu.Unlock()
	for _, e := range ends {
		e.Release()
	}
	if ctx.Err() != nil {
		// ctx is done, so what is left has a deadline of its own, inside
		// the Runner.
		return s.stopAll(context.WithoutCancel(ctx))
	}
	return err
}

func (s *Server) stopAll(ctx context.Context) error {
	infos, err := s.Runner.List(ctx)
	if err != nil {
		return err
	}
	for _, in := range infos {
		if in.Running {
			if err := s.Runner.Stop(ctx, in.Name); err != nil {
				s.log().Warn("could not stop a container", "container", in.Name, "err", err)
			}
		}
	}
	return nil
}

// known is a listener that hands on only connections from users who may
// ask.
type known struct {
	net.Listener
	allow func(uid uint32) bool
	log   *slog.Logger
}

func (k *known) Accept() (net.Conn, error) {
	for {
		c, err := k.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := peer(c)
		if err == nil && k.allow != nil && k.allow(uid) {
			return c, nil
		}
		k.log.Warn("turned away somebody who may not ask for containers", "uid", uid, "err", err)
		c.Close()
	}
}

// peer is the user at the other end of a unix socket, as the kernel has it.
func peer(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return cred.Uid, nil
}

func (s *Server) handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /ensure", s.ensure)
	m.HandleFunc("POST /exec", s.exec)
	m.HandleFunc("POST /cancel", s.cancel)
	m.HandleFunc("POST /put", s.put)
	m.HandleFunc("POST /listen", s.listen)
	named := func(check func(path string) error, do func(context.Context, nameRequest) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in nameRequest
			if !read(w, r, &in) || !ok(w, checkName(in.Name)) || check != nil && !ok(w, check(in.Path)) {
				return
			}
			answer(w, struct{}{}, do(r.Context(), in))
		}
	}
	m.HandleFunc("POST /stop", named(nil, func(ctx context.Context, in nameRequest) error { return s.stop(ctx, in.Name) }))
	m.HandleFunc("POST /remove", named(nil, func(ctx context.Context, in nameRequest) error { return s.remove(ctx, in.Name) }))
	m.HandleFunc("POST /delete", named(checkPath, func(ctx context.Context, in nameRequest) error { return s.Runner.Delete(ctx, in.Name, in.Path) }))
	m.HandleFunc("POST /delete-folder", named(cell.CheckPath, func(ctx context.Context, in nameRequest) error { return s.Runner.DeleteFolder(ctx, in.Name, in.Path) }))
	m.HandleFunc("POST /get", s.reads(checkPath, func(ctx context.Context, in nameRequest, w io.Writer) error {
		return s.Runner.Get(ctx, in.Name, in.Path, w)
	}))
	m.HandleFunc("POST /get-inside", s.reads(cell.CheckPath, func(ctx context.Context, in nameRequest, w io.Writer) error {
		if in.Most <= 0 {
			return errors.New("that is no number of bytes")
		}
		return s.Runner.GetInside(ctx, in.Name, in.Path, in.Most, w)
	}))
	m.HandleFunc("POST /get-folder", s.reads(cell.CheckFolder, func(ctx context.Context, in nameRequest, w io.Writer) error {
		return s.Runner.GetFolder(ctx, in.Name, in.Path, w)
	}))
	m.HandleFunc("POST /written", func(w http.ResponseWriter, r *http.Request) {
		var in nameRequest
		if !read(w, r, &in) || !ok(w, checkName(in.Name)) {
			return
		}
		n, err := s.Runner.Written(r.Context(), in.Name)
		answer(w, n, err)
	})
	m.HandleFunc("POST /kept", func(w http.ResponseWriter, r *http.Request) {
		var in keepRequest
		if !read(w, r, &in) || !ok(w, checkKeep(in.Keep)) {
			return
		}
		n, err := s.Runner.Kept(r.Context(), in.Keep)
		answer(w, n, err)
	})
	m.HandleFunc("POST /remove-keep", func(w http.ResponseWriter, r *http.Request) {
		var in keepRequest
		if !read(w, r, &in) || !ok(w, checkKeep(in.Keep)) {
			return
		}
		answer(w, struct{}{}, s.Runner.RemoveKeep(r.Context(), in.Keep))
	})
	m.HandleFunc("POST /empty-keep", func(w http.ResponseWriter, r *http.Request) {
		var in keepRequest
		if !read(w, r, &in) || !ok(w, checkKeep(in.Keep)) || !ok(w, checkRange(in.Range)) {
			return
		}
		answer(w, struct{}{}, s.Runner.EmptyKeep(r.Context(), cell.Spec{Image: s.Image, Range: in.Range, Keep: in.Keep}))
	})
	m.HandleFunc("POST /list", func(w http.ResponseWriter, r *http.Request) {
		infos, err := s.Runner.List(r.Context())
		answer(w, infos, err)
	})
	m.HandleFunc("POST /ranges", func(w http.ResponseWriter, r *http.Request) {
		n, err := s.Runner.Ranges(r.Context())
		answer(w, n, err)
	})
	return m
}

// read takes a request apart and refuses one with a word it does not know:
// a daemon of another build that asks for something more is told so, and not
// given something less.
func read(w http.ResponseWriter, r *http.Request, into any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return ok(w, fmt.Errorf("the request could not be read: %w", err))
	}
	// Read to its end, which is when the server begins to notice a caller
	// that has gone.
	_, _ = io.Copy(io.Discard, d.Buffered())
	_, _ = io.Copy(io.Discard, r.Body)
	return true
}

// ok answers a request that asks for what it may not.
func ok(w http.ResponseWriter, err error) bool {
	if err != nil {
		write(w, http.StatusBadRequest, failure{Error: err.Error()})
	}
	return err == nil
}

func answer(w http.ResponseWriter, v any, err error) {
	if err != nil {
		f := failure{Error: err.Error()}
		if errors.Is(err, cell.ErrNoRange) {
			f.Kind = kindNoRange
		}
		write(w, http.StatusInternalServerError, f)
		return
	}
	write(w, http.StatusOK, v)
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) ensure(w http.ResponseWriter, r *http.Request) {
	var in ensureRequest
	if !read(w, r, &in) || !ok(w, checkName(in.Name)) || !ok(w, checkRange(in.Range)) {
		return
	}
	if !idForm.MatchString(in.Person) || !idForm.MatchString(in.Conversation) {
		ok(w, errors.New("a container is for a person and a conversation"))
		return
	}
	if in.Keep != "" && !ok(w, checkKeep(in.Keep)) {
		return
	}
	spec := cell.Spec{Name: in.Name, Image: s.Image, Person: in.Person, Conversation: in.Conversation,
		Range: in.Range, Limits: s.Limits, Keep: in.Keep}
	if in.Reach {
		s.mu.Lock()
		e := s.ends[in.Name]
		s.mu.Unlock()
		if e == nil {
			ok(w, errors.New("no sockets are open for this container"))
			return
		}
		spec.Socket, spec.Agent = e.Socket, e.AgentDir
	}
	if err := s.room(r.Context(), in.Name); err != nil {
		answer(w, nil, err)
		return
	}
	proxy, err := s.Runner.Ensure(r.Context(), spec)
	s.started(in.Name, err == nil)
	answer(w, ensureAnswer{Proxy: proxy}, err)
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var in execRequest
	if !read(w, r, &in) || !ok(w, checkName(in.Name)) {
		return
	}
	if !tokenForm.MatchString(in.ID) {
		ok(w, errors.New("a command needs an id"))
		return
	}
	for _, kv := range in.Env {
		// One with no value would be filled in from this process's own
		// environment.
		if !envForm.MatchString(kv) {
			ok(w, errors.New("a variable is a name and a value"))
			return
		}
	}
	for _, v := range in.Handed {
		if !cell.ValidVarName(v.Name) {
			ok(w, errors.New("a secret is handed over under a variable's name"))
			return
		}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.mu.Lock()
	if s.execs == nil {
		s.execs = map[string]context.CancelFunc{}
	}
	s.execs[in.ID] = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.execs, in.ID)
		s.mu.Unlock()
	}()
	res, err := s.Runner.Exec(ctx, in.Name, in.Env, in.Handed, in.Command)
	answer(w, res, err)
}

// cancel stops a command and leaves its own request to answer with what it
// had printed, which closing the connection would lose.
func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if !read(w, r, &in) {
		return
	}
	s.mu.Lock()
	stop := s.execs[in.ID]
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	answer(w, struct{}{}, nil)
}

func (s *Server) put(w http.ResponseWriter, r *http.Request) {
	name, path := r.URL.Query().Get("name"), r.URL.Query().Get("path")
	if !ok(w, checkName(name)) || !ok(w, checkPath(path)) {
		return
	}
	answer(w, struct{}{}, s.Runner.Put(r.Context(), name, path, r.Body))
}

// reads answers with the bytes of a file, or of a folder's archive.
func (s *Server) reads(check func(path string) error, from func(ctx context.Context, in nameRequest, w io.Writer) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in nameRequest
		if !read(w, r, &in) || !ok(w, checkName(in.Name)) || !ok(w, check(in.Path)) {
			return
		}
		w.Header().Set("Trailer", errorTrailer)
		w.Header().Set("Content-Type", "application/octet-stream")
		if err := from(r.Context(), in, w); err != nil {
			w.Header().Set(errorTrailer, strings.Map(func(r rune) rune {
				if r < ' ' || r > '~' {
					return ' '
				}
				return r
			}, err.Error()))
		}
	}
}

// listen opens the sockets one container reaches the daemon by, and hands
// them over. They are there for as long as the daemon keeps the connection
// it asked on, so a daemon that dies leaves none behind.
//
// The daemon is given the sockets themselves and no place on the disk. A
// directory both accounts could write would let the daemon put a link where
// this process is about to mount something, and have any file of this
// account's in a container.
func (s *Server) listen(w http.ResponseWriter, r *http.Request) {
	var in nameRequest
	if !read(w, r, &in) || !ok(w, checkName(in.Name)) {
		return
	}
	hj, isHijacker := w.(http.Hijacker)
	if !isHijacker {
		ok(w, errors.New("this connection cannot carry sockets"))
		return
	}
	c, _, err := hj.Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	uc, isUnix := c.(*net.UnixConn)
	if !isUnix {
		return
	}
	refuse := func(err error) {
		s.log().Warn("could not open a container's sockets", "container", in.Name, "err", err)
		b, _ := json.Marshal(listenAnswer{Error: err.Error()})
		_, _ = uc.Write(append(b, '\n'))
	}

	s.mu.Lock()
	if old := s.ends[in.Name]; old != nil {
		// The daemon before this one, or the same one after it lost track.
		old.Release()
		delete(s.ends, in.Name)
	}
	e, err := egress.Listen(s.Sockets, strings.TrimPrefix(in.Name, "fintan-"))
	if err == nil {
		if s.ends == nil {
			s.ends = map[string]*egress.Endpoint{}
		}
		s.ends[in.Name] = e
	}
	s.mu.Unlock()
	if err != nil {
		refuse(err)
		return
	}
	defer func() {
		s.mu.Lock()
		if s.ends[in.Name] == e {
			delete(s.ends, in.Name)
			e.Release()
		}
		s.mu.Unlock()
	}()

	if err := send(uc, listenAnswer{Socket: e.Socket, Agent: e.AgentDir}, e.Proxy, e.Agent); err != nil {
		refuse(err)
		return
	}
	// Nothing more is said on it. What is waited for is its end, or this
	// process's own.
	defer context.AfterFunc(r.Context(), func() { uc.Close() })()
	_, _ = io.Copy(io.Discard, uc)
}

// send writes one line with listeners beside it, and closes this process's
// own hold on them, so that they end when the daemon's do.
func send(uc *net.UnixConn, v any, listeners ...net.Listener) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var fds []int
	for _, ln := range listeners {
		ul := ln.(*net.UnixListener)
		// Its file stays when this copy closes.
		ul.SetUnlinkOnClose(false)
		defer ul.Close()
		f, err := ul.File()
		if err != nil {
			return err
		}
		defer f.Close()
		fds = append(fds, int(f.Fd()))
	}
	_, _, err = uc.WriteMsgUnix(append(b, '\n'), syscall.UnixRights(fds...), nil)
	return err
}
