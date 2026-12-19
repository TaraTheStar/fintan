// SPDX-License-Identifier: AGPL-3.0-or-later

package starter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/celltest"
	"github.com/TaraTheStar/fintan/internal/egress"
)

const name = "fintan-0123456789abcdef"

// runner records the spec it is given, and can be made to fail or to wait.
type runner struct {
	celltest.Runner
	specs   []cell.Spec
	stopped []string
	ensure  error
	exec    func(ctx context.Context) (cell.Result, error)
}

func (r *runner) Ensure(ctx context.Context, spec cell.Spec) (string, error) {
	r.specs = append(r.specs, spec)
	if r.ensure != nil {
		return "", r.ensure
	}
	return r.Runner.Ensure(ctx, spec)
}

func (r *runner) Stop(ctx context.Context, name string) error {
	r.stopped = append(r.stopped, name)
	return r.Runner.Stop(ctx, name)
}

func (r *runner) Exec(ctx context.Context, name string, env []string, handed []cell.Var, command string) (cell.Result, error) {
	if r.exec != nil {
		return r.exec(ctx)
	}
	return r.Runner.Exec(ctx, name, env, handed, command)
}

func self(uid uint32) bool { return uid == uint32(os.Getuid()) }

// start runs a Server in this process and answers with a Client of it, its
// socket, and what ends it.
func start(t *testing.T, r cell.Runner, allow func(uint32) bool) (*Client, *Server, string, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fst")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ask")
	ln, err := ListenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Runner: r, Image: "its-own-image", Limits: cell.Limits{Memory: 7}, Sockets: filepath.Join(dir, "s"), Allow: allow}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Serve(ctx, ln); close(done) }()
	end := func() { cancel(); <-done }
	t.Cleanup(func() { end(); os.RemoveAll(dir) })
	return Dial(path), s, path, end
}

// What a daemon asks for arrives as it asked, with the image and limits
// the process has for itself.
func TestAContainerIsAskedFor(t *testing.T) {
	r := &runner{}
	r.Reply = func(_, command string) cell.Result {
		return cell.Result{Output: "ran " + command, ExitCode: 3, Truncated: true}
	}
	c, _, _, _ := start(t, r, self)
	ctx := context.Background()
	proxy, err := c.Ensure(ctx, cell.Spec{Name: name, Person: "p1", Conversation: "c1", Range: 2, Keep: name + "-keep",
		Image: "another", Limits: cell.Limits{Memory: 1 << 40}})
	if err != nil || proxy != "" {
		t.Fatalf("%q, %v", proxy, err)
	}
	want := cell.Spec{Name: name, Person: "p1", Conversation: "c1", Range: 2, Keep: name + "-keep", Image: "its-own-image", Limits: cell.Limits{Memory: 7}}
	if len(r.specs) != 1 || !reflect.DeepEqual(r.specs[0], want) {
		t.Errorf("made with %+v", r.specs)
	}
	handed := []cell.Var{{Name: "TOKEN", Value: "a 'value'\nof two lines"}}
	res, err := c.Exec(ctx, name, []string{"A=b=c", "NO_PROXY="}, handed, "ls -l")
	if err != nil || res.Output != "ran ls -l" || res.ExitCode != 3 || !res.Truncated {
		t.Errorf("%+v, %v", res, err)
	}
	if e := r.Execs()[len(r.Execs())-1]; !reflect.DeepEqual(e.Handed, handed) || !reflect.DeepEqual(e.Env, []string{"A=b=c", "NO_PROXY="}) {
		t.Errorf("ran with %+v", e)
	}
	big := bytes.Repeat([]byte("a file\x00\xff"), 1<<17)
	if err := c.Put(ctx, name, "/work/a file & more", bytes.NewReader(big)); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := c.Get(ctx, name, "/work/a file & more", &got); err != nil || !bytes.Equal(got.Bytes(), big) {
		t.Errorf("a file came back as %d bytes of %d, %v", got.Len(), len(big), err)
	}
	if err := c.Get(ctx, name, "/work/nothing", io.Discard); err == nil {
		t.Error("a file that is not there was read")
	}
	got.Reset()
	if err := c.GetInside(ctx, name, "/work/a file & more", 1000, &got); err != nil || !bytes.Equal(got.Bytes(), big[:1000]) {
		t.Errorf("the start of a file came back as %d bytes, %v", got.Len(), err)
	}
	got.Reset()
	if err := c.GetFolder(ctx, name, "/work", &got); err != nil || !bytes.HasPrefix(got.Bytes(), []byte{0x1f, 0x8b}) {
		t.Errorf("a folder came back as %d bytes, %v", got.Len(), err)
	}
	got.Reset()
	if err := c.GetFolder(ctx, name, "/work/nothing", &got); err == nil || !strings.Contains(err.Error(), "No such file") || got.Len() != 0 {
		t.Errorf("a folder that is not there: %d bytes, %v", got.Len(), err)
	}
	if infos, err := c.List(ctx); err != nil || len(infos) != 1 || infos[0].Name != name || infos[0].Person != "p1" {
		t.Errorf("listed %+v, %v", infos, err)
	}
	if n, err := c.Ranges(ctx); err != nil || n != 16 {
		t.Errorf("%d ranges, %v", n, err)
	}
	if _, err := c.Written(ctx, name); err != nil {
		t.Error(err)
	}
	if _, err := c.Kept(ctx, name+"-keep"); err != nil {
		t.Error(err)
	}
	for what, err := range map[string]error{"delete": c.Delete(ctx, name, "/keep/x"), "delete-folder": c.DeleteFolder(ctx, name, "/keep/d"), "stop": c.Stop(ctx, name), "remove": c.Remove(ctx, name),
		"empty": c.EmptyKeep(ctx, cell.Spec{Keep: name + "-keep", Range: 2}), "remove-keep": c.RemoveKeep(ctx, name+"-keep")} {
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	r.ensure = cell.ErrNoRange
	if _, err := c.Ensure(ctx, cell.Spec{Name: name, Person: "p1", Conversation: "c1"}); !errors.Is(err, cell.ErrNoRange) {
		t.Errorf("no range left: %v", err)
	}
}

// Nothing that is asked for reaches podman as anything but what it is.
func TestWhatMayNotBeAskedFor(t *testing.T) {
	r := &runner{}
	c, _, _, _ := start(t, r, self)
	ctx := context.Background()
	for what, err := range map[string]error{
		"a flag for a name":     c.Stop(ctx, "--all"),
		"another's container":   c.Remove(ctx, "postgres"),
		"a forwarder":           c.Stop(ctx, name+"-fwd"),
		"two names":             c.Stop(ctx, name+" "+name),
		"another's volume":      c.RemoveKeep(ctx, "postgres-data"),
		"a directory to empty":  c.EmptyKeep(ctx, cell.Spec{Keep: "/home"}),
		"a range below nothing": c.EmptyKeep(ctx, cell.Spec{Keep: name + "-keep", Range: -1}),
		"a file elsewhere":      c.Put(ctx, name, "/etc/passwd", strings.NewReader("x")),
		"a way out of /work":    c.Get(ctx, name, "/work/../etc/shadow", io.Discard),
		"a folder to delete":    c.DeleteFolder(ctx, name, "/etc"),
		"all that is kept":      c.DeleteFolder(ctx, name, "/keep"),
		"a folder elsewhere":    c.GetFolder(ctx, name, "/etc", io.Discard),
		"a folder by a way out": c.GetFolder(ctx, name, "/keep/..", io.Discard),
		"a file to look at":     c.GetInside(ctx, name, cell.AuthorityPath, 10, io.Discard),
		"a look at no bytes":    c.GetInside(ctx, name, "/work/x", 0, io.Discard),
		"a file that is set up": c.GetFolder(ctx, name, cell.AuthorityPath, io.Discard),
	} {
		if err == nil {
			t.Errorf("%s: done", what)
		}
	}
	for what, spec := range map[string]cell.Spec{
		"a directory of the host's to keep": {Name: name, Person: "p", Conversation: "c", Keep: "/home"},
		"another's volume to keep":          {Name: name, Person: "p", Conversation: "c", Keep: "postgres-data"},
		"options on what is kept":           {Name: name, Person: "p", Conversation: "c", Keep: name + "-keep:/x"},
		"a label of two lines":              {Name: name, Person: "p\nq", Conversation: "c"},
		"nobody's":                          {Name: name, Conversation: "c"},
		"the account's own users":           {Name: name, Person: "p", Conversation: "c", Range: -1},
		"sockets nobody opened":             {Name: name, Person: "p", Conversation: "c", Socket: "/home/user/.ssh/agent", Agent: "/home/user"},
	} {
		if _, err := c.Ensure(ctx, spec); err == nil {
			t.Errorf("%s: made", what)
		}
	}
	if _, err := c.Exec(ctx, name, []string{"HOME"}, nil, "env"); err == nil {
		t.Error("a variable was filled in from the process's own environment")
	}
	if _, err := c.Exec(ctx, name, nil, []cell.Var{{Name: "A;reboot", Value: "x"}}, "env"); err == nil {
		t.Error("a secret was handed over under a name that is a command")
	}
	if _, err := c.Listen("../../x"); err == nil {
		t.Error("sockets were opened somewhere else")
	}
	if len(r.specs) != 0 || len(r.Execs()) != 0 {
		t.Errorf("the runner was asked for %+v and %+v", r.specs, r.Execs())
	}
	// A request with a word this build does not have is refused, and not
	// done without it.
	if err := c.ask(ctx, "/stop", map[string]string{"name": name, "signal": "KILL"}, nil); err == nil {
		t.Error("a request with a word of its own was done")
	}
}

func TestOnlyTheDaemonsAccountMayAsk(t *testing.T) {
	r := &runner{}
	c, _, _, _ := start(t, r, func(uint32) bool { return false })
	if _, err := c.List(context.Background()); err == nil {
		t.Error("somebody else was answered")
	}
	if _, err := c.Listen("0123456789abcdef"); err == nil {
		t.Error("somebody else was given sockets")
	}
}

// A command that is stopped says what it had printed.
func TestAStoppedCommandStillAnswers(t *testing.T) {
	running := make(chan struct{})
	r := &runner{exec: func(ctx context.Context) (cell.Result, error) {
		close(running)
		<-ctx.Done()
		return cell.Result{Output: "got this far", ExitCode: -1}, nil
	}}
	c, _, _, _ := start(t, r, self)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-running; cancel() }()
	res, err := c.Exec(ctx, name, nil, nil, "sleep 1000")
	if err != nil || res.Output != "got this far" || res.ExitCode != -1 {
		t.Errorf("%+v, %v", res, err)
	}
}

// The sockets are the process's own files and the daemon's to answer on. A
// daemon that lets go leaves nothing, and knows when the process has gone.
func TestSocketsAreHandedOver(t *testing.T) {
	r := &runner{}
	c, s, path, end := start(t, r, self)
	ctx := context.Background()
	broker := &egress.Broker{Listen: c.Listen, DialContext: func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() { b.Write([]byte("hello")); b.Close() }()
		return a, nil
	}}
	open := func() *egress.Lease {
		t.Helper()
		l, err := broker.Open(egress.Holder{Name: name, Agent: strings.TrimPrefix(name, "fintan-"), Hosts: []string{"a.example:443"}, Grows: true})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	reached := func(l *egress.Lease) bool {
		conn, err := net.Dial("unix", l.Socket())
		if err != nil {
			return false
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, "CONNECT a.example:443 HTTP/1.1\r\nHost: a.example:443\r\n\r\n")
		out, _ := io.ReadAll(conn)
		return strings.HasSuffix(string(out), "hello")
	}
	l := open()
	if !reached(l) || !l.Alive() {
		t.Error("the lease does not answer on the sockets it was handed")
	}
	if conn, err := net.Dial("unix", filepath.Join(l.Agent(), egress.AgentSocket)); err != nil {
		t.Errorf("nor its agent: %v", err)
	} else {
		conn.Close()
	}
	if _, err := c.Ensure(ctx, cell.Spec{Name: name, Person: "p", Conversation: "c", Socket: "anything", Agent: "/anywhere"}); err != nil {
		t.Fatal(err)
	}
	if got := r.specs[0]; got.Socket != l.Socket() || got.Agent != l.Agent() || !strings.HasPrefix(got.Agent, s.Sockets) {
		t.Errorf("the container was given %q and %q", got.Socket, got.Agent)
	}

	l.Close()
	for range 100 {
		if left, _ := os.ReadDir(s.Sockets); len(left) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if left, _ := os.ReadDir(s.Sockets); len(left) != 0 {
		t.Errorf("left after the lease closed: %v", left)
	}
	if _, err := c.Ensure(ctx, cell.Spec{Name: name, Person: "p", Conversation: "c", Socket: "x"}); err == nil {
		t.Error("a container was started on sockets that are gone")
	}

	// The process ends and another begins.
	l = open()
	end()
	for range 200 {
		if !l.Alive() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if l.Alive() {
		t.Error("the lease does not know its sockets are gone")
	}
	if _, err := c.List(ctx); !errors.Is(err, ErrAway) {
		t.Errorf("with nobody there: %v", err)
	}
	l.Close()
	if len(r.stopped) == 0 {
		t.Error("the process ended and left a container running")
	}
	ln, err := ListenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	next := &Server{Runner: r, Sockets: s.Sockets, Allow: self}
	go func() { next.Serve(ctx2, ln); close(done) }()
	defer func() { cancel(); <-done }()
	l = open()
	defer l.Close()
	if !reached(l) {
		t.Error("the next process hands over sockets that do not answer")
	}
	if _, err := ListenAt(path); err == nil {
		t.Error("a second process took the place of one that is running")
	}
}

// A box goes on working when the process that starts its containers ends
// and begins again under it.
func TestAManagerOutlivesTheProcess(t *testing.T) {
	r := &runner{}
	r.Reply = func(string, string) cell.Result { return cell.Result{Output: "ok"} }
	c, s, path, end := start(t, r, self)
	broker := &egress.Broker{Listen: c.Listen}
	var lease *egress.Lease
	m := &cell.Manager{Runner: c, Box: "b", Image: "i", Open: func(n string, _ func(string, bool)) (cell.Lease, error) {
		l, err := broker.Open(egress.Holder{Name: n, Agent: strings.TrimPrefix(n, "fintan-"), Grows: true})
		if err != nil {
			return nil, err
		}
		lease = l
		return bare{l}, nil
	}}
	defer m.Close()
	ctx := context.Background()
	k := cell.Key{Person: "p1", Conversation: "c1"}
	if res, err := m.Run(ctx, k, nil, "true"); err != nil || res.Output != "ok" {
		t.Fatalf("%+v %v", res, err)
	}
	end()
	if _, err := m.Run(ctx, k, nil, "true"); !errors.Is(err, ErrAway) {
		t.Errorf("while it is away: %v", err)
	}
	// The next one is there at once here, sooner than any process starts,
	// and so before the end of the first has been noticed.
	for until := time.Now().Add(10 * time.Second); lease.Alive(); time.Sleep(time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the end of the process was never noticed")
		}
	}
	ln, err := ListenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	next := &Server{Runner: r, Sockets: s.Sockets, Allow: self}
	go func() { next.Serve(ctx2, ln); close(done) }()
	defer func() { cancel(); <-done }()
	if res, err := m.Run(ctx, k, nil, "true"); err != nil || res.Output != "ok" {
		t.Errorf("once it is back: %+v %v", res, err)
	}
}

// bare is a lease with no logins and no keys.
type bare struct{ *egress.Lease }

func (bare) SetLogins([]cell.Login) error { return nil }
func (bare) SetKeys([]cell.SSHKey) error  { return nil }

// The process holds to the number itself, whatever it is asked.
func TestNoMoreRunThanMayAtOnce(t *testing.T) {
	r := &runner{}
	c, s, _, _ := start(t, r, self)
	s.AtOnce = 2
	ctx := context.Background()
	n := func(i int) string { return fmt.Sprintf("fintan-%016x", i) }
	ensure := func(i int) error {
		_, err := c.Ensure(ctx, cell.Spec{Name: n(i), Person: "p", Conversation: "c"})
		return err
	}
	for _, i := range []int{1, 2, 1} {
		if err := ensure(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensure(3); err == nil || !strings.Contains(err.Error(), "as many as may at once") {
		t.Errorf("a third: %v", err)
	}
	if err := c.Stop(ctx, n(1)); err != nil {
		t.Fatal(err)
	}
	if err := ensure(3); err != nil {
		t.Errorf("after one was stopped: %v", err)
	}
	// One that ended without being asked to holds no place.
	r.Runner.Stop(ctx, n(2))
	if err := ensure(4); err != nil {
		t.Errorf("after one ended by itself: %v", err)
	}
	r.ensure = errors.New("podman failed")
	c.Remove(ctx, n(4))
	if err := ensure(5); err == nil {
		t.Fatal("it did not fail")
	}
	r.ensure = nil
	if err := ensure(6); err != nil {
		t.Errorf("one that could not be started holds a place: %v", err)
	}
}
