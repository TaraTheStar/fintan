// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

var fullSpec = Spec{
	Name: "fintan-abc", Image: "docker.io/library/alpine:3",
	Person: "p1", Conversation: "c1", Range: 2,
	Limits: Limits{Memory: 1 << 30, Processes: 256, CPUs: 1.5},
}

// The arguments are the whole of what a container is allowed, so they are
// pinned against a literal.
func TestRunArgsFull(t *testing.T) {
	got := RunArgs("box1", fullSpec)
	want := []string{"run", "-d", "--name", "fintan-abc",
		"--label", "fintan.box=box1", "--label", "fintan.person=p1", "--label", "fintan.conversation=c1",
		"--network", "fintan-abc-net", "--dns", "none", "--no-hosts", "--hostname", "cell",
		"--uidmap", "0:8193:4096", "--gidmap", "0:8193:4096",
		"--security-opt", "no-new-privileges",
		"--memory", "1073741824", "--memory-swap", "1073741824",
		"--pids-limit", "256", "--cpus", "1.5",
		"docker.io/library/alpine:3", "sleep", "infinity"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RunArgs =\n %q\nwant\n %q", got, want)
	}
}

// What must never appear, whatever the spec: a mount of anything on the
// host but the agent's directory, a network that routes, a host's own users, or an environment.
func TestRunArgsGiveNothingOfTheHost(t *testing.T) {
	withAgent := fullSpec
	withAgent.Agent = "/run/box/c1"
	for _, spec := range []Spec{fullSpec, withAgent, {Name: "n", Image: "i"}} {
		args := RunArgs("b", spec)
		for i, a := range args {
			switch {
			case a == "--volume" && spec.Agent != "" && args[i+1] == "/run/box/c1:/run/fintan:ro":
			case a == "--volume" || a == "-v" || a == "--mount" || strings.HasPrefix(a, "--volume=") || strings.HasPrefix(a, "--mount="):
				t.Errorf("a container is given a mount: %q", args)
			case a == "--env" || a == "-e" || a == "--env-file" || strings.HasPrefix(a, "--env="):
				t.Errorf("a container's configuration is given an environment: %q", args)
			case a == "--privileged" || a == "--cap-add" || strings.HasPrefix(a, "--cap-add="):
				t.Errorf("a container is given privileges: %q", args)
			case a == "--userns" || strings.HasPrefix(a, "--userns="):
				t.Errorf("a container's users are mapped some other way: %q", args)
			case a == "--network" && args[i+1] != spec.Name+"-net":
				t.Errorf("a container is on %q, not its own network", args[i+1])
			case strings.HasPrefix(a, "--network="), a == "--net", strings.HasPrefix(a, "--net="):
				t.Errorf("a container's network is set a second way: %q", args)
			case a == "--uidmap" && strings.HasPrefix(args[i+1], "0:0:"):
				t.Errorf("root in a container is the account that holds podman: %q", args[i+1])
			}
		}
		if !slices.Contains(args, "--no-hosts") || !slices.Contains(args, "none") {
			t.Errorf("a container is given the host's resolver or hosts file: %q", args)
		}
	}
}

// Two people's containers never share a host user.
func TestRangesDoNotOverlap(t *testing.T) {
	seen := map[string]bool{}
	end := 0
	for r := range 16 {
		s := fullSpec
		s.Range = r
		args := RunArgs("b", s)
		m := args[slices.Index(args, "--uidmap")+1]
		if seen[m] {
			t.Fatalf("range %d repeats %q", r, m)
		}
		seen[m] = true
		start := 1 + r*RangeSize
		if start <= end {
			t.Fatalf("range %d starts at %d, inside the one before it", r, start)
		}
		end = start + RangeSize - 1
	}
	if end != 65536 {
		t.Errorf("sixteen ranges end at %d, want the 65536 an ordinary account holds", end)
	}
}

func TestNetworkArgsIsInternalWithNoResolver(t *testing.T) {
	got := NetworkArgs("box1", fullSpec)
	want := []string{"network", "create", "--ignore", "--internal", "--disable-dns", "--label", "fintan.box=box1", "fintan-abc-net"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NetworkArgs = %q, want %q", got, want)
	}
}

func TestExecArgsGiveEnvToTheCommandAlone(t *testing.T) {
	got := ExecArgs("fintan-abc", []string{"https_proxy=http://10.0.0.2:8080"}, false, "echo hi")
	want := []string{"exec", "--env", "https_proxy=http://10.0.0.2:8080", "fintan-abc", "sh", "-c", inWork, "sh", "echo hi"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExecArgs = %q, want %q", got, want)
	}
	// The command is one argument to sh, whatever is in it.
	got = ExecArgs("n", nil, false, "echo a; rm -rf / --no-preserve-root")
	if len(got) != 7 || got[6] != "echo a; rm -rf / --no-preserve-root" {
		t.Errorf("ExecArgs split the command: %q", got)
	}
}

func TestSubordinateCountsOneUnbrokenRun(t *testing.T) {
	cases := map[string]int{
		"         0       1000          1\n         1     100000      65536\n": 65536,
		"0 1000 1\n1 100000 4096\n4097 300000 4096\n":                          8192,
		"0 1000 1\n": 0,
		"0 1000 1\n1 100000 1000\n5000 300000 4096\n": 1000,
		"": 0,
	}
	for in, want := range cases {
		if got := subordinate(in); got != want {
			t.Errorf("subordinate(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestCappedKeepsTheStartAndTakesEverything(t *testing.T) {
	c := &capped{max: 10}
	for _, s := range []string{"12345", "6789", "abcdef", "more"} {
		if n, err := c.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("Write(%q) = %d, %v: a command must never be failed by what it prints", s, n, err)
		}
	}
	if c.String() != "123456789a" || !c.cut {
		t.Errorf("kept %q cut=%v, want the first ten bytes and cut", c.String(), c.cut)
	}
}

func TestAvailableMissingBinary(t *testing.T) {
	err := (&Podman{Bin: "fintan-no-such-runtime"}).Available()
	if err == nil || !strings.Contains(err.Error(), "install podman") {
		t.Fatalf("err = %v, want one that says what to do", err)
	}
}

// ---- the Manager, against a Runner that only records ----

type fakeRunner struct {
	mu      sync.Mutex
	calls   []string
	exists  map[string]bool
	running map[string]bool
	written int64
	kept    int64
	infos   []Info
	block   chan struct{} // an Exec waits on it when set
	env     []string      // what the last Exec was given
	handed  []Var         // and what it was handed
	reply   func(command string) Result
	execErr error // returned by each Exec when set
	// ensureErr is returned by Ensure when set, after the container is
	// started: where the forwarder beside it fails.
	ensureErr error
	measured  error  // returned by Kept and Written when set
	during    func() // called inside each Exec when set
}

func newFake() *fakeRunner {
	return &fakeRunner{exists: map[string]bool{}, running: map[string]bool{}}
}

func (f *fakeRunner) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeRunner) said() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeRunner) isRunning(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[name]
}

func (f *fakeRunner) Ensure(_ context.Context, s Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !f.exists[s.Name]:
		f.calls = append(f.calls, "make "+s.Name)
	case !f.running[s.Name]:
		f.calls = append(f.calls, "start "+s.Name)
	}
	f.exists[s.Name], f.running[s.Name] = true, true
	if f.ensureErr != nil {
		return "", f.ensureErr
	}
	if s.Socket == "" {
		return "", nil
	}
	return "http://forwarder:8080", nil
}

func (f *fakeRunner) Exec(ctx context.Context, name string, env []string, handed []Var, command string) (Result, error) {
	f.note("exec " + name + " " + command)
	f.mu.Lock()
	f.env = append([]string(nil), env...)
	f.handed = append([]Var(nil), handed...)
	during, reply := f.during, f.reply
	f.mu.Unlock()
	if during != nil {
		during()
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			f.mu.Lock()
			f.running[name] = false
			f.mu.Unlock()
			return Result{ExitCode: -1}, nil
		}
	}
	if f.execErr != nil {
		return Result{}, f.execErr
	}
	if reply != nil {
		return reply(command), nil
	}
	return Result{Output: "ran " + command}, nil
}

func (f *fakeRunner) Stop(_ context.Context, name string) error {
	f.note("stop " + name)
	f.mu.Lock()
	f.running[name] = false
	f.mu.Unlock()
	return nil
}

func (f *fakeRunner) Remove(_ context.Context, name string) error {
	f.note("remove " + name)
	f.mu.Lock()
	delete(f.exists, name)
	delete(f.running, name)
	f.mu.Unlock()
	return nil
}

func (f *fakeRunner) Put(_ context.Context, name, path string, r io.Reader) error {
	b, _ := io.ReadAll(r)
	f.note("put " + name + " " + path + " " + string(b))
	return nil
}
func (f *fakeRunner) Get(_ context.Context, name, path string, w io.Writer) error {
	f.note("get " + name + " " + path)
	_, err := io.WriteString(w, "contents of "+path)
	return err
}
func (f *fakeRunner) GetInside(_ context.Context, name, path string, most int64, w io.Writer) error {
	f.note("get inside " + name + " " + path)
	// A container whose own programs take no notice of how much is wanted.
	for {
		if _, err := io.WriteString(w, "contents of "+path); err != nil || path != "/work/endless" {
			return err
		}
	}
}
func (f *fakeRunner) GetFolder(_ context.Context, name, path string, w io.Writer) error {
	f.note("get folder " + name + " " + path)
	_, err := io.WriteString(w, "archive of "+path)
	return err
}
func (f *fakeRunner) Delete(_ context.Context, name, path string) error {
	f.note("delete " + name + " " + path)
	return nil
}
func (f *fakeRunner) DeleteFolder(_ context.Context, name, path string) error {
	f.note("delete folder " + name + " " + path)
	return nil
}
func (f *fakeRunner) RemoveKeep(_ context.Context, keep string) error {
	f.note("remove keep " + keep)
	return nil
}
func (f *fakeRunner) EmptyKeep(_ context.Context, s Spec) error {
	f.note(fmt.Sprintf("empty %s range %d", s.Keep, s.Range))
	return nil
}
func (f *fakeRunner) List(context.Context) ([]Info, error)           { return f.infos, nil }
func (f *fakeRunner) Written(context.Context, string) (int64, error) { return f.written, f.measured }
func (f *fakeRunner) Kept(context.Context, string) (int64, error)    { return f.kept, f.measured }
func (f *fakeRunner) Ranges(context.Context) (int, error)            { return 16, nil }

var key = Key{Person: "p1", Conversation: "c1"}

func TestManagerMakesOnceAndComesBack(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	name := m.Name(key)
	for _, c := range []string{"one", "two"} {
		res, err := m.Run(context.Background(), key, nil, c)
		if err != nil || res.Output != "ran "+c {
			t.Fatalf("Run(%q) = %+v, %v", c, res, err)
		}
	}
	want := []string{"make " + name, "exec " + name + " one", "exec " + name + " two"}
	if got := f.said(); !reflect.DeepEqual(got, want) {
		t.Errorf("the runner was asked %q, want %q", got, want)
	}
}

// Another conversation, another person and another box each get a container
// of their own.
func TestManagerNamesAreApart(t *testing.T) {
	m := &Manager{Box: "b"}
	names := map[string]bool{
		m.Name(key): true,
		m.Name(Key{Person: "p1", Conversation: "c2"}): true,
		m.Name(Key{Person: "p2", Conversation: "c1"}): true,
		(&Manager{Box: "other"}).Name(key):            true,
		m.Name(Key{Person: "p1c", Conversation: "1"}): true,
		m.Name(Key{Person: "p", Conversation: "1c1"}): true,
	}
	if len(names) != 6 {
		t.Errorf("two containers share a name: %v", names)
	}
	if n := m.Name(key); strings.Contains(n, "p1") || strings.Contains(n, "c1") {
		t.Errorf("the name %q shows whose it is", n)
	}
}

func TestManagerStopsAnIdleContainerAndStartsItAgain(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: 30 * time.Millisecond}
	defer m.Close()
	name := m.Name(key)
	if _, err := m.Run(context.Background(), key, nil, "one"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.isRunning(name) {
		if time.Now().After(deadline) {
			t.Fatal("an idle container was never stopped")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := m.Run(context.Background(), key, nil, "two"); err != nil {
		t.Fatal(err)
	}
	got := f.said()
	want := []string{"make " + name, "exec " + name + " one", "stop " + name, "start " + name, "exec " + name + " two"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the runner was asked %q, want %q", got, want)
	}
}

// A container is not stopped for idleness under a command that is still
// running in it, however long the command takes.
func TestManagerDoesNotStopUnderACommand(t *testing.T) {
	f := newFake()
	f.block = make(chan struct{})
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: 10 * time.Millisecond}
	defer m.Close()
	done := make(chan struct{})
	go func() {
		m.Run(context.Background(), key, nil, "long")
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	if slices.Contains(f.said(), "stop "+m.Name(key)) {
		t.Fatal("the container was stopped while its command ran")
	}
	close(f.block)
	<-done
}

// Commands in one container run one at a time; two conversations do not
// wait on each other.
func TestManagerRunsOneCommandAtATimeInEach(t *testing.T) {
	f := newFake()
	f.block = make(chan struct{})
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	other := Key{Person: "p1", Conversation: "c2"}
	var wg sync.WaitGroup
	for _, k := range []Key{key, key, other} {
		wg.Go(func() { m.Run(context.Background(), k, nil, "x") })
	}
	time.Sleep(100 * time.Millisecond)
	execs := map[string]int{}
	for _, c := range f.said() {
		if strings.HasPrefix(c, "exec ") {
			execs[strings.Fields(c)[1]]++
		}
	}
	if execs[m.Name(key)] != 1 || execs[m.Name(other)] != 1 {
		t.Errorf("commands running at once: %v, want one in each container", execs)
	}
	close(f.block)
	wg.Wait()
}

func TestManagerRefusesAFullContainer(t *testing.T) {
	f := newFake()
	f.written = 3 << 20
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, Limits: Limits{Disk: 2 << 20}}
	defer m.Close()
	_, err := m.Run(context.Background(), key, nil, "echo")
	if !errors.Is(err, ErrFull) || !strings.Contains(err.Error(), "3 MB") {
		t.Fatalf("err = %v, want ErrFull naming the size", err)
	}
	for _, c := range f.said() {
		if strings.HasPrefix(c, "exec ") {
			t.Errorf("a command ran in a full container: %q", c)
		}
	}
	f.written = 1 << 20
	if _, err := m.Run(context.Background(), key, nil, "echo"); err != nil {
		t.Errorf("a container under its limit was refused: %v", err)
	}
}

func TestManagerRemoveWaitsForACommand(t *testing.T) {
	f := newFake()
	f.block = make(chan struct{})
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	name := m.Name(key)
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		m.Run(ctx, key, nil, "long")
		close(ran)
	}()
	time.Sleep(50 * time.Millisecond)
	removed := make(chan struct{})
	go func() {
		m.Remove(context.Background(), key)
		close(removed)
	}()
	select {
	case <-removed:
		t.Fatal("the container was removed under a running command")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-ran
	<-removed
	if got := f.said(); got[len(got)-1] != "remove "+name {
		t.Errorf("last call = %q, want the removal", got[len(got)-1])
	}
}

func TestSweepRemovesWhatHasNoOpenConversation(t *testing.T) {
	f := newFake()
	f.infos = []Info{
		{Name: "open-running", Person: "p1", Conversation: "open", Running: true},
		{Name: "open-stopped", Person: "p1", Conversation: "open2"},
		{Name: "ended", Person: "p1", Conversation: "ended", Running: true},
		{Name: "gone-person", Person: "p9", Conversation: "open", Running: true},
		{Name: "bare-network"},
	}
	m := &Manager{Runner: f, Box: "b", Image: "img"}
	open := func(person, conv string) bool { return person == "p1" && strings.HasPrefix(conv, "open") }
	if err := m.Sweep(context.Background(), open); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop open-running", "remove ended", "remove gone-person", "remove bare-network"}
	if got := f.said(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sweep did %q, want %q", got, want)
	}
}

// A sweep can come late, when what starts containers was not answering.
func TestALateSweepLeavesWhatIsInUse(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	m.Run(context.Background(), key, nil, "x")
	f.infos = []Info{{Name: m.Name(key), Person: key.Person, Conversation: key.Conversation, Running: true}}
	if err := m.Sweep(context.Background(), func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if !f.isRunning(m.Name(key)) {
		t.Error("the sweep took a container that is in use")
	}
}

func TestStopPersonStopsOnlyTheirs(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	theirs := Key{Person: "p2", Conversation: "c1"}
	m.Run(context.Background(), key, nil, "x")
	m.Run(context.Background(), theirs, nil, "x")
	m.StopPerson(context.Background(), "p2")
	if f.isRunning(m.Name(theirs)) || !f.isRunning(m.Name(key)) {
		t.Errorf("after stopping p2: p2 running=%v, p1 running=%v", f.isRunning(m.Name(theirs)), f.isRunning(m.Name(key)))
	}
}

func TestCloseStopsWhatIsRunningAndRefusesMore(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	m.Run(context.Background(), key, nil, "x")
	m.Close()
	if f.isRunning(m.Name(key)) {
		t.Error("a container was left running by Close")
	}
	if _, err := m.Run(context.Background(), key, nil, "x"); err == nil {
		t.Error("a command ran after Close")
	}
}

// fakeLease stands for a broker's lease.
type fakeLease struct {
	mu     sync.Mutex
	sets   [][]string
	logins []Login
	keys   []SSHKey
	closed bool
	gone   bool
	refuse func(host string, home bool)
}

func (l *fakeLease) Socket() string { return "/run/lease.sock" }
func (l *fakeLease) Set(hosts []string) {
	l.mu.Lock()
	l.sets = append(l.sets, append([]string(nil), hosts...))
	l.mu.Unlock()
}
func (l *fakeLease) SetKeys(keys []SSHKey) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys = keys
	return nil
}

func (l *fakeLease) Agent() string { return "/agents/x" }

func (l *fakeLease) Alive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.gone
}

func (l *fakeLease) SetLogins(logins []Login) error {
	l.mu.Lock()
	l.logins = append([]Login(nil), logins...)
	l.mu.Unlock()
	return nil
}
func (l *fakeLease) Authority() ([]byte, error) {
	return []byte("-----BEGIN CERTIFICATE-----\nlease\n-----END CERTIFICATE-----\n"), nil
}
func (l *fakeLease) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	return nil
}
func (l *fakeLease) last() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sets[len(l.sets)-1]
}

// A container has one lease for as long as it exists, opened at its first
// command with whatever it may reach then, changed without being reopened,
// and closed when the container goes.
func TestManagerGivesAContainerOneLease(t *testing.T) {
	f := newFake()
	var leases []*fakeLease
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour,
		Open: func(name string, refused func(string, bool)) (Lease, error) {
			l := &fakeLease{refuse: refused}
			leases = append(leases, l)
			return l, nil
		}}
	defer m.Close()

	// Before any command there is nothing to change.
	m.SetHosts(key, []string{"pypi.org:443"})
	if len(leases) != 0 {
		t.Fatal("a lease was opened for a container nothing has run in")
	}

	// The first command has a lease and a proxy with nothing granted, so
	// what it tries is refused by something that can say what it was.
	f.during = func() {
		leases[0].refuse("pypi.org:443", false)
		leases[0].refuse("pypi.org:443", false)
		leases[0].refuse("router.internal.example:443", true)
	}
	res, err := m.Run(context.Background(), key, nil, "pip install x")
	if err != nil {
		t.Fatal(err)
	}
	if len(leases) != 1 || len(leases[0].last()) != 0 {
		t.Fatalf("leases after the first command: %+v", leases)
	}
	if got := strings.Join(f.env, " "); !strings.Contains(got, "HTTPS_PROXY=http://forwarder:8080") || !strings.Contains(got, "https_proxy=http://forwarder:8080") || !strings.Contains(got, "NO_PROXY= ") {
		t.Errorf("the command was given %q", got)
	}
	want := []Refused{{Host: "pypi.org:443"}, {Host: "router.internal.example:443", Home: true}}
	if !reflect.DeepEqual(res.Refused, want) {
		t.Errorf("Refused = %+v, want each host once: %+v", res.Refused, want)
	}

	// What was refused is reported once.
	f.during = nil
	res, _ = m.Run(context.Background(), key, []string{"pypi.org:443"}, "pip install x")
	if len(res.Refused) != 0 {
		t.Errorf("an old refusal was reported again: %+v", res.Refused)
	}
	if len(leases) != 1 || !reflect.DeepEqual(leases[0].last(), []string{"pypi.org:443"}) {
		t.Fatalf("the second command's lease: %d leases, last set %v", len(leases), leases[0].last())
	}

	// A change between commands reaches the lease at once.
	m.SetHosts(key, nil)
	if len(leases[0].last()) != 0 {
		t.Error("a host taken back was left on the lease until the next command")
	}
	m.SetHosts(Key{Person: "p2", Conversation: "c1"}, []string{"evil.example:443"})
	if len(leases) != 1 || len(leases[0].last()) != 0 {
		t.Error("another person's change reached this container's lease")
	}

	if err := m.Remove(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	if !leases[0].closed {
		t.Error("removing the container left its lease open")
	}
	// A new container of the same conversation would have a new one.
	m.Run(context.Background(), key, nil, "true")
	if len(leases) != 2 {
		t.Errorf("%d leases after the container was removed and made again", len(leases))
	}
	m.Close()
	if !leases[1].closed {
		t.Error("closing the manager left a lease open")
	}
}

// A container that asks for new hosts in a loop does not grow what is kept.
func TestManagerBoundsWhatItRemembersWasRefused(t *testing.T) {
	f := newFake()
	var lease *fakeLease
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour,
		Open: func(_ string, refused func(string, bool)) (Lease, error) {
			lease = &fakeLease{refuse: refused}
			return lease, nil
		}}
	defer m.Close()
	f.during = func() {
		for i := range 1000 {
			lease.refuse(fmt.Sprintf("h%d.example:443", i), false)
		}
	}
	res, _ := m.Run(context.Background(), key, nil, "x")
	if len(res.Refused) != refusedKept {
		t.Errorf("%d refusals kept, want %d", len(res.Refused), refusedKept)
	}
}

func TestProxyEnvIsNothingWithoutAProxy(t *testing.T) {
	if env := ProxyEnv(""); env != nil {
		t.Errorf("ProxyEnv(\"\") = %v", env)
	}
}

// The forwarder's binary has to run with no loader beside it.
func TestStagingRefusesADynamicBinary(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to stand for a dynamically linked binary")
	}
	if requireStatic(sh) == nil {
		t.Skip("this machine's sh is linked statically")
	}
	dir := t.TempDir()
	err = stageBinary(dir, sh)
	if err == nil || !strings.Contains(err.Error(), "CGO_ENABLED=0") {
		t.Fatalf("staging a dynamic binary: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fintan")); err == nil {
		t.Error("a binary that cannot run was staged anyway")
	}
}

func TestStagingCopiesOnceAndAgainWhenTheBinaryChanges(t *testing.T) {
	dir, src := t.TempDir(), filepath.Join(t.TempDir(), "fintan")
	if err := os.WriteFile(src, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := stageBinary(dir, src); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "fintan")
	if b, _ := os.ReadFile(staged); string(b) != "one" {
		t.Fatalf("staged %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dir, "run")); err != nil || !fi.IsDir() {
		t.Error("no directory to mount the socket on")
	}
	before, _ := os.Stat(staged)
	if err := stageBinary(dir, src); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(staged); !after.ModTime().Equal(before.ModTime()) {
		t.Error("an unchanged binary was copied again")
	}
	if err := os.WriteFile(src, []byte("two!"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := stageBinary(dir, src); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(staged); string(b) != "two!" {
		t.Errorf("a changed binary was not staged again: %q", b)
	}
}

func TestKeptDirectoryArguments(t *testing.T) {
	spec := Spec{Name: "fintan-abc", Image: "img", Person: "p1", Conversation: "c1", Range: 2, Keep: "fintan-xyz-keep"}
	got := strings.Join(KeepArgs("box1", spec), " ")
	// Owned by the first user of the person's range, which is root in
	// their containers.
	for _, want := range []string{"volume create --ignore", "--label fintan.box=box1", "--label fintan.person=p1", "--opt o=uid=8193,gid=8193", "fintan-xyz-keep"} {
		if !strings.Contains(got, want) {
			t.Errorf("KeepArgs = %q, without %q", got, want)
		}
	}
	if run := strings.Join(RunArgs("box1", spec), " "); !strings.Contains(run, "--volume fintan-xyz-keep:/keep ") {
		t.Errorf("RunArgs does not mount the kept directory: %q", run)
	}
	spec.Keep = ""
	if run := strings.Join(RunArgs("box1", spec), " "); strings.Contains(run, "--volume") {
		t.Errorf("a container with no kept directory has something mounted: %q", run)
	}
	// One for each person, whatever the conversation, and none shared.
	m := &Manager{Box: "b"}
	if m.KeepName("p1") == m.KeepName("p2") || m.KeepName("p1") == (&Manager{Box: "other"}).KeepName("p1") {
		t.Error("two people, or two boxes, share a kept directory")
	}
	if m.spec(key).Keep != m.spec(Key{Person: "p1", Conversation: "c2"}).Keep {
		t.Error("two conversations of one person have different kept directories")
	}
	if strings.Contains(m.KeepName("p1"), "p1") {
		t.Error("the kept directory's name shows whose it is")
	}
}

func TestCheckPath(t *testing.T) {
	for _, ok := range []string{"/work/a.txt", "/work/d/e f.csv", "/keep/notes.md", "/work/..a"} {
		if err := CheckPath(ok); err != nil {
			t.Errorf("CheckPath(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/work", "/work/", "/etc/passwd", "/work/../etc/passwd", "/keep/a/../../etc/shadow",
		"work/a", "/work//a", "/work/a\nb", "/work/a\x00", "/workshop/a", "/keep/./a", "/proc/self/environ"} {
		if err := CheckPath(bad); err == nil {
			t.Errorf("CheckPath(%q) was accepted", bad)
		}
	}
}

// execFake answers the Manager's own commands with what it is told to.
type execFake struct {
	*fakeRunner
	answers map[string]string
}

func (e execFake) Exec(ctx context.Context, name string, env []string, handed []Var, command string) (Result, error) {
	for prefix, out := range e.answers {
		if strings.HasPrefix(command, prefix) {
			return Result{Output: out}, nil
		}
	}
	return e.fakeRunner.Exec(ctx, name, env, handed, command)
}

func TestManagerListsFilesAndMovesThem(t *testing.T) {
	f := execFake{newFake(), map[string]string{
		"[ -d '/work' ]": "d 4096 1700000000 /work/repo\nf 5000 1700000200 /work/out.csv\nf 7 1700000100 /work/with space.txt\n" +
			"not a line at all\nf 3 x /work/bad\nf 9 1700000000 /etc/passwd\nf 9 1700000000 /work/repo/deeper\nrest of a name\n",
	}}
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	files, err := m.Files(context.Background(), key, WorkPath)
	if err != nil {
		t.Fatal(err)
	}
	want := Listing{Entries: []File{{Path: "/work/repo", Modified: 1700000000, Folder: true},
		{Path: "/work/out.csv", Size: 5000, Modified: 1700000200}, {Path: "/work/with space.txt", Size: 7, Modified: 1700000100}}}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("Files = %+v, want %+v", files, want)
	}

	name := m.Name(key)
	if err := m.Put(context.Background(), key, "/work/in.txt", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := m.Get(context.Background(), key, "/keep/notes.md", &out); err != nil || out.String() != "contents of /keep/notes.md" {
		t.Fatalf("Get = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := m.GetFolder(context.Background(), key, KeepPath, &out); err != nil || out.String() != "archive of /keep" {
		t.Fatalf("GetFolder = %q, %v", out.String(), err)
	}
	said := strings.Join(f.said(), "\n")
	for _, want := range []string{"put " + name + " /work/in.txt hello", "get " + name + " /keep/notes.md", "get folder " + name + " /keep"} {
		if !strings.Contains(said, want) {
			t.Errorf("the runner was not asked %q:\n%s", want, said)
		}
	}
	// A path outside the two directories never reaches the runner.
	if err := m.Get(context.Background(), key, "/etc/shadow", &out); err == nil {
		t.Error("a file outside the container's two directories was read")
	}
	if err := m.GetFolder(context.Background(), key, "/etc", &out); err == nil {
		t.Error("a folder outside the container's two directories was read")
	}
	if _, err := m.Files(context.Background(), key, "/work/../etc"); err == nil {
		t.Error("a folder outside the container's two directories was listed")
	}
	if err := m.Put(context.Background(), key, "/work/../etc/x", strings.NewReader("x")); err == nil {
		t.Error("a file was written outside the container's two directories")
	}
	if strings.Contains(strings.Join(f.said(), "\n"), "shadow") || strings.Contains(strings.Join(f.said(), "\n"), "etc") {
		t.Error("a refused path reached the runner")
	}

	// Only a kept file is deleted from outside: what is in /work goes with
	// its conversation.
	if err := m.Delete(context.Background(), key, "/keep/notes.md"); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(context.Background(), key, "/work/out.csv"); err == nil {
		t.Error("a file of the conversation's own was deleted from outside it")
	}
	if said := strings.Join(f.said(), "\n"); !strings.Contains(said, "delete "+name+" /keep/notes.md") || strings.Contains(said, "delete "+name+" /work") {
		t.Errorf("deleting asked the runner:\n%s", said)
	}

	if err := m.DeleteFolder(context.Background(), key, "/keep/repo"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/keep", "/keep/", "/keep/..", "/keep/../work", "/work", "/work/repo", "/"} {
		if err := m.DeleteFolder(context.Background(), key, path); err == nil {
			t.Errorf("the folder %q was deleted from outside", path)
		}
	}
	var deleted []string
	for _, s := range f.said() {
		if strings.HasPrefix(s, "delete folder ") {
			deleted = append(deleted, s)
		}
	}
	if len(deleted) != 1 || deleted[0] != "delete folder "+name+" /keep/repo" {
		t.Errorf("deleting folders asked the runner %q", deleted)
	}

	if err := m.EmptyKeep(context.Background(), "p1", 3); err != nil {
		t.Fatal(err)
	}
	if last := f.said()[len(f.said())-1]; last != "empty "+m.KeepName("p1")+" range 3" {
		t.Errorf("emptying asked the runner %q", last)
	}
}

// A folder too large to list says so, whether it has too many folders, too
// many files, or names too long for what is kept of a command's output.
func TestAListingSaysWhenThereIsMore(t *testing.T) {
	lines := func(kind string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s 1 1700000000 /work/%s%04d\n", kind, kind, i)
		}
		return b.String()
	}
	for name, c := range map[string]struct {
		res  Result
		held int
		more bool
	}{
		"all of it":        {Result{Output: lines("d", filesShown) + lines("f", filesShown)}, 2 * filesShown, false},
		"too many folders": {Result{Output: lines("d", filesShown+1) + lines("f", 3)}, filesShown + 3, true},
		"too many files":   {Result{Output: lines("d", 3) + lines("f", filesShown+1)}, filesShown + 3, true},
		"cut short":        {Result{Output: lines("f", 3) + "f 1 1700000000 /work/half-a-na", Truncated: true}, 3, true},
	} {
		if got := readListing(WorkPath, c.res); len(got.Entries) != c.held || got.More != c.more {
			t.Errorf("%s: %d entries, more %v; want %d, %v", name, len(got.Entries), got.More, c.held, c.more)
		}
	}
}

// A kept directory over its limit refuses commands and files, and says how
// to get under it.
func TestManagerRefusesWhenTheKeptDirectoryIsFull(t *testing.T) {
	f := newFake()
	f.kept = 3000 << 10
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, Limits: Limits{Kept: 2 << 20}}
	defer m.Close()
	_, err := m.Run(context.Background(), key, nil, "echo")
	if !errors.Is(err, ErrKeepFull) || !strings.Contains(err.Error(), "holds 3 MB") || !strings.Contains(err.Error(), "may hold 2 MB") {
		t.Fatalf("Run over the limit: %v", err)
	}
	if err := m.Put(context.Background(), key, "/keep/more", strings.NewReader("x")); !errors.Is(err, ErrKeepFull) {
		t.Errorf("Put over the limit: %v", err)
	}
	// Reading out is how a person saves what is there before deleting it.
	var out strings.Builder
	if err := m.Get(context.Background(), key, "/keep/a", &out); err != nil {
		t.Errorf("Get over the limit: %v", err)
	}
}

// A run of a task has none of its person's kept directory, and the task's
// own only where its approval gave it one.
func TestATasksContainerHasNoKeptDirectoryOfItsPersons(t *testing.T) {
	m := &Manager{Box: "b", Image: "img"}
	conv := m.spec(Key{Person: "p1", Conversation: "c1"})
	run := m.spec(Key{Person: "p1", Conversation: "r1", Task: 7})
	keeps := m.spec(Key{Person: "p1", Conversation: "r2", Task: 7, TaskKeeps: true})
	other := m.spec(Key{Person: "p1", Conversation: "r3", Task: 8, TaskKeeps: true})
	if run.Keep != "" {
		t.Errorf("a run's container has the kept directory %q", run.Keep)
	}
	if keeps.Keep == "" || keeps.Keep == conv.Keep || keeps.Keep == other.Keep {
		t.Errorf("a task's own directory is %q; its person's is %q and another task's %q", keeps.Keep, conv.Keep, other.Keep)
	}
	if keeps.Keep != m.TaskKeepName("p1", 7) || m.TaskKeepName("p1", 7) == m.TaskKeepName("p2", 7) {
		t.Error("a task's directory is not its own, or is shared between two people's tasks of one number")
	}
	f := newFake()
	m.Runner = f
	if err := m.RemoveTaskKeep(context.Background(), "p1", 7); err != nil {
		t.Fatal(err)
	}
	if got := f.said(); len(got) != 1 || got[0] != "remove keep "+keeps.Keep {
		t.Errorf("removing a task's directory asked %q", got)
	}
}

// A command handed secrets reads them from its input. Nothing of them is in
// its arguments, which every process on the machine can list.
func TestHandedSecretsAreNotInTheArguments(t *testing.T) {
	got := ExecArgs("n", []string{"https_proxy=x"}, true, "echo hi")
	want := []string{"exec", "--interactive", "--env", "https_proxy=x", "n", "sh", "-c", inWorkHanded, "sh", "echo hi"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExecArgs = %q, want %q", got, want)
	}
}

// The text that sets variables is shell source: a value is quoted so that
// nothing in it is read, and a name that is no identifier never gets in.
func TestPreambleQuotesEveryValue(t *testing.T) {
	got, err := preamble([]Var{{"A", "plain"}, {"B_2", "it's $(id) `id` \"x\"\nline two; rm -rf /"}, {"C", ""}})
	if err != nil {
		t.Fatal(err)
	}
	want := "export A='plain'\nexport B_2='it'\\''s $(id) `id` \"x\"\nline two; rm -rf /'\nexport C=''\n"
	if got != want {
		t.Errorf("preamble = %q, want %q", got, want)
	}
	for _, name := range []string{"", "1A", "A B", "A;id", "A=1", "A$(id)", "Ä", strings.Repeat("A", 65)} {
		if _, err := preamble([]Var{{name, "v"}}); err == nil {
			t.Errorf("%q was written into shell source", name)
		}
	}
	if _, err := preamble([]Var{{"A", "a\x00b"}}); err == nil {
		t.Error("a value with a zero byte was handed over")
	}
}

func TestCutTakesExactValuesOutOfOutput(t *testing.T) {
	vars := []Var{{"TOKEN", "ghp_abcdef123456"}, {"LONGER", "ghp_abcdef123456-and-more"}, {"PIN", "12"}, {"KEY", "line one\nline two"}}
	for _, c := range []struct {
		name, in string
		cutOff   bool
		want     string
	}{
		{"an echoed token", "fatal: bad token ghp_abcdef123456 for host\n", false, "fatal: bad token [secret TOKEN] for host\n"},
		{"twice", "ghp_abcdef123456 ghp_abcdef123456", false, "[secret TOKEN] [secret TOKEN]"},
		{"one inside another", "x ghp_abcdef123456-and-more y", false, "x [secret LONGER] y"},
		{"over two lines", "a line one\nline two b", false, "a [secret KEY] b"},
		{"too short to look for", "12 files, 12 dirs", false, "12 files, 12 dirs"},
		{"none there", "nothing to see", false, "nothing to see"},
		{"cut off partway through one", "key: line one\nli", true, "key: [secret KEY]"},
		{"the same text when nothing was cut off", "key: line one\nli", false, "key: line one\nli"},
		// Encoded, it gets past. The test is here so that nobody reads
		// Cut as a promise it does not make.
		{"encoded", "Z2hwX2FiY2RlZjEyMzQ1Ng==", false, "Z2hwX2FiY2RlZjEyMzQ1Ng=="},
	} {
		if got := Cut(c.in, c.cutOff, vars); got != c.want {
			t.Errorf("%s: Cut = %q, want %q", c.name, got, c.want)
		}
	}
}

// The manager hands a command its secrets and cuts them from what it
// printed.
func TestRunWithHandsOverAndCuts(t *testing.T) {
	f := newFake()
	f.reply = func(string) Result { return Result{Output: "using s3cr3t-value now\n"} }
	m := &Manager{Runner: f, Box: "b", Image: "img"}
	res, err := m.RunWith(context.Background(), Key{Person: "p1", Conversation: "c1"}, nil, []Var{{"TOKEN", "s3cr3t-value"}}, "tool")
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "using [secret TOKEN] now\n" {
		t.Errorf("Output = %q", res.Output)
	}
	if len(f.handed) != 1 || f.handed[0].Name != "TOKEN" {
		t.Errorf("the command was handed %v", f.handed)
	}
	for _, said := range f.said() {
		if strings.Contains(said, "s3cr3t-value") {
			t.Errorf("the value is in what the runner was asked outside the command's input: %q", said)
		}
	}
}

// A container is made to trust its lease's authority the first time a
// login is used in it, and not again for that lease. Without a login it is
// never told of one.
func TestAContainerTrustsItsLeaseOnlyForALogin(t *testing.T) {
	f := newFake()
	lease := &fakeLease{}
	m := &Manager{Runner: f, Box: "b", Image: "img", Open: func(string, func(string, bool)) (Lease, error) { return lease, nil }}
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1"}
	trusts := func() int {
		n := 0
		for _, c := range f.said() {
			if strings.Contains(c, "fintan-container-begin") {
				n++
			}
		}
		return n
	}
	if _, err := m.Run(ctx, k, []string{"a.example:443"}, "true"); err != nil {
		t.Fatal(err)
	}
	if trusts() != 0 || slices.Contains(f.env, "NODE_EXTRA_CA_CERTS="+AuthorityPath) {
		t.Error("a container with no login was made to trust an authority")
	}
	g := Given{Hosts: []string{"a.example:443"}, Logins: []Login{{Host: "git.example:443", Name: "GH"}}}
	for range 2 {
		if _, err := m.RunGiven(ctx, k, g, "true"); err != nil {
			t.Fatal(err)
		}
	}
	if trusts() != 1 {
		t.Errorf("the authority was put in the container %d times, want once", trusts())
	}
	if !slices.Contains(f.env, "SSL_CERT_FILE="+systemRoots) {
		t.Errorf("the command was not pointed at the authority: %q", f.env)
	}
	// The login's host is one the lease permits, though nobody named it as
	// a host.
	if got := lease.last(); !slices.Equal(got, []string{"a.example:443", "git.example:443"}) {
		t.Errorf("the lease permits %q", got)
	}
	if len(lease.logins) != 1 || lease.logins[0].Name != "GH" {
		t.Errorf("the lease has the logins %+v", lease.logins)
	}
	// Taking it back reaches the lease at once, without a command.
	m.SetGiven(k, Given{Hosts: []string{"a.example:443"}})
	if got := lease.last(); len(lease.logins) != 0 || !slices.Equal(got, []string{"a.example:443"}) {
		t.Errorf("after it was taken back the lease has %+v and permits %q", lease.logins, got)
	}

	// A box that gives its containers no network cannot use one, and says
	// so and runs nothing.
	m2 := &Manager{Runner: newFake(), Box: "b", Image: "img"}
	if _, err := m2.RunGiven(ctx, k, g, "true"); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Errorf("a login with no network: %v", err)
	}
}

// A container is told how to use an SSH key when it is given one, again
// when its keys change, and never when it had none.
func TestAContainerIsSetUpForItsSSHKeys(t *testing.T) {
	f := newFake()
	lease := &fakeLease{}
	m := &Manager{Runner: f, Box: "b", Image: "img", Open: func(string, func(string, bool)) (Lease, error) { return lease, nil }}
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1"}
	setups := func() int {
		n := 0
		for _, c := range f.said() {
			if strings.Contains(c, "chmod 755 "+sshConnectPath) {
				n++
			}
		}
		return n
	}
	if _, err := m.Run(ctx, k, nil, "true"); err != nil {
		t.Fatal(err)
	}
	if setups() != 0 {
		t.Error("a container with no key was set up for one")
	}
	key := testSigner(t).PublicKey()
	g := Given{Keys: []SSHKey{{Host: "git.example:22", User: "git", Name: "GIT", Public: key, HostKey: key}}}
	for range 2 {
		if _, err := m.RunGiven(ctx, k, g, "true"); err != nil {
			t.Fatal(err)
		}
	}
	if setups() != 1 {
		t.Errorf("set up %d times for one key, want once", setups())
	}
	if got := lease.last(); !slices.Equal(got, []string{"git.example:22"}) || len(lease.keys) != 1 {
		t.Errorf("the lease permits %q and holds %d keys", got, len(lease.keys))
	}
	if _, err := m.Run(ctx, k, nil, "true"); err != nil {
		t.Fatal(err)
	}
	if setups() != 2 || len(lease.keys) != 0 {
		t.Errorf("after it was taken back: set up %d times, %d keys held", setups(), len(lease.keys))
	}

	config, hosts := SSHConfig([]SSHKey{
		{Host: "git.example:2222", User: "ada", HostKey: key}, {Host: "code.example:22", User: "git", HostKey: key}})
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if hosts != "code.example "+line+"\n[git.example]:2222 "+line+"\n" {
		t.Errorf("the host keys are %q", hosts)
	}
	for _, want := range []string{"Host code.example\n  Port 22\n  User git\n", "Host git.example\n  Port 2222\n  User ada\n",
		"StrictHostKeyChecking yes", "IdentityAgent /run/fintan/agent", "ForwardAgent no"} {
		if !strings.Contains(config, want) {
			t.Errorf("the configuration lacks %q:\n%s", want, config)
		}
	}
}

func testSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A container that is removed for going unused is followed by a new one,
// which is set up from nothing.
func TestRemovingAnUnusedContainer(t *testing.T) {
	f := newFake()
	var leases []*fakeLease
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, Open: func(string, func(string, bool)) (Lease, error) {
		l := &fakeLease{}
		leases = append(leases, l)
		return l, nil
	}}
	defer m.Close()
	ctx := context.Background()
	g := Given{Logins: []Login{{Host: "git.example:443", Name: "GH"}}}
	count := func(what string) int {
		n := 0
		for _, c := range f.said() {
			if strings.Contains(c, what) {
				n++
			}
		}
		return n
	}
	if _, err := m.RunGiven(ctx, key, g, "true"); err != nil {
		t.Fatal(err)
	}
	never := func() error { t.Error("said to be removed"); return nil }
	if err := m.RemoveUnused(ctx, key, func() bool { return false }, never); err != nil || count("remove ") != 0 {
		t.Fatalf("one in use: %v, %q", err, f.said())
	}

	// A command that comes while it is being decided waits, and then runs in
	// a new container, after the removal has been written down.
	done := make(chan error, 1)
	written := false
	err := m.RemoveUnused(ctx, key, func() bool {
		go func() {
			_, err := m.RunGiven(ctx, key, g, "later")
			if err == nil && !written {
				err = errors.New("it ran before the removal was written down")
			}
			done <- err
		}()
		time.Sleep(20 * time.Millisecond)
		return true
	}, func() error { written = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if count("remove ") != 1 || !f.isRunning(m.Name(key)) {
		t.Errorf("did %q", f.said())
	}
	if count("fintan-container-begin") != 2 {
		t.Errorf("the new container was made to trust the authority %d times in all, want twice", count("fintan-container-begin"))
	}
	if len(leases) != 2 || !leases[0].closed || leases[1].closed {
		t.Errorf("%d leases; the old one has to be closed and the new one open", len(leases))
	}
}

// What a container is given is read once it is free to run the command, so
// a host taken back while the command waited is not given again by it.
func TestAHostTakenBackWhileACommandWaitedStaysTakenBack(t *testing.T) {
	f := newFake()
	f.block = make(chan struct{})
	lease := &fakeLease{}
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour,
		Open: func(string, func(string, bool)) (Lease, error) { return lease, nil }}
	defer m.Close()
	var mu sync.Mutex
	hosts := []string{"a.example:443"}
	give := func() (Given, error) {
		mu.Lock()
		defer mu.Unlock()
		return Given{Hosts: slices.Clone(hosts)}, nil
	}
	done := make(chan error, 2)
	run := func(command string) {
		_, err := m.RunGiving(context.Background(), key, give, command)
		done <- err
	}
	go run("first")
	for !slices.ContainsFunc(f.said(), func(c string) bool { return strings.HasSuffix(c, "first") }) {
		time.Sleep(time.Millisecond)
	}
	go run("second")
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	hosts = nil
	mu.Unlock()
	m.Regive(key, func() Given { g, _ := give(); return g })
	close(f.block)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := lease.last(); len(got) != 0 {
		t.Errorf("the container was given %q again", got)
	}
}

// Whatever waited for a container that has since gone makes no other.
func TestWhatWaitedForAContainerThatEndedMakesNoOther(t *testing.T) {
	f := newFake()
	gone := errors.New("gone")
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, Allowed: func(Key) error { return gone }}
	defer m.Close()
	if _, err := m.Files(context.Background(), key, WorkPath); !errors.Is(err, gone) {
		t.Errorf("Files: %v", err)
	}
	if _, err := m.Run(context.Background(), key, nil, "true"); !errors.Is(err, gone) {
		t.Errorf("Run: %v", err)
	}
	if said := f.said(); len(said) != 0 {
		t.Errorf("podman was asked for %q", said)
	}
}

// An error can quote what the command printed, so it is cut as output is,
// and is still the error it was.
func TestAnErrorIsCutOfWhatTheCommandWasHanded(t *testing.T) {
	f := newFake()
	inner := errors.New("inner")
	f.execErr = fmt.Errorf("run the command: Error: login failed for s3cr3t-value, then s3cr3t-va: %w", inner)
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	_, err := m.RunWith(context.Background(), key, nil, []Var{{"TOKEN", "s3cr3t-value"}}, "tool")
	if err == nil || strings.Contains(err.Error(), "s3cr3t-value") || !strings.Contains(err.Error(), "[secret TOKEN]") || !errors.Is(err, inner) {
		t.Errorf("got %v", err)
	}
}

// What something other than its person reads is bounded whatever the
// container answers, and is under the directories a person is shown.
func TestAFileReadForAPersonaIsBounded(t *testing.T) {
	f := newFake()
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour}
	defer m.Close()
	ctx := context.Background()
	const want = "contents of /work/a"
	if b, err := m.GetInside(ctx, key, "/work/a", int64(len(want))); err != nil || string(b) != want {
		t.Errorf("a file of just the size = %q, %v", b, err)
	}
	for path, most := range map[string]int64{"/work/a": int64(len(want)) - 1, "/work/endless": 1 << 20} {
		if b, err := m.GetInside(ctx, key, path, most); !errors.Is(err, ErrFileTooLarge) || b != nil {
			t.Errorf("%s with room for %d = %d bytes, %v", path, most, len(b), err)
		}
	}
	for _, path := range []string{"/etc/passwd", "/work/../etc/passwd", "/work", "work/a", "/working/a", ""} {
		if _, err := m.GetInside(ctx, key, path, 100); err == nil {
			t.Errorf("%q was read", path)
		}
	}
}

// A container that was started and then could not be made ready is stopped.
// Left running it would hold its memory with no place counted for it, and
// nothing would ever stop it.
func TestAContainerThatCouldNotBeMadeReadyIsStopped(t *testing.T) {
	f := newFake()
	f.ensureErr = errors.New("the forwarder would not start")
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, AtOnce: 1}
	defer m.Close()
	if _, err := m.Run(context.Background(), key, nil, "echo"); err == nil || !strings.Contains(err.Error(), "forwarder") {
		t.Fatalf("err = %v, want what went wrong", err)
	}
	if f.isRunning(m.Name(key)) {
		t.Error("the container was left running")
	}
	// Its place is free: the one place there is goes to another.
	f.ensureErr = nil
	other := Key{Person: "p1", Conversation: "c2"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := m.Run(ctx, other, nil, "echo"); err != nil {
		t.Errorf("the next container found no place: %v", err)
	}
}

// What cannot be measured in the time allowed is refused as full, with what
// its person can do about it, and not as a fault they can do nothing with.
func TestWhatCannotBeMeasuredInTimeIsRefusedAsFull(t *testing.T) {
	f := newFake()
	f.measured = fmt.Errorf("measure: %w", ErrSlow)
	m := &Manager{Runner: f, Box: "b", Image: "img", Idle: time.Hour, Limits: Limits{Kept: 2 << 20}}
	defer m.Close()
	_, err := m.Run(context.Background(), key, nil, "echo")
	if !errors.Is(err, ErrKeepFull) || !strings.Contains(err.Error(), "in the page") {
		t.Errorf("a kept directory too large to count: %v", err)
	}
	m.Limits = Limits{Disk: 2 << 20}
	if _, err := m.Run(context.Background(), key, nil, "echo"); !errors.Is(err, ErrFull) {
		t.Errorf("a container too large to measure: %v", err)
	}
	// Any other failure to measure is said as what it was.
	f.measured = errors.New("podman is not there")
	if _, err := m.Run(context.Background(), key, nil, "echo"); errors.Is(err, ErrFull) || err == nil {
		t.Errorf("a measuring that failed outright: %v", err)
	}
}

// The limits are given again whenever a stopped container is started, so a
// limit that was lowered reaches the containers made before it was.
func TestLimitArgsAreTheSameMadeAndStarted(t *testing.T) {
	l := Limits{Memory: 1 << 30, Processes: 256, CPUs: 1.5}
	want := "--memory 1073741824 --memory-swap 1073741824 --pids-limit 256 --cpus 1.5"
	if got := strings.Join(limitArgs(l), " "); got != want {
		t.Errorf("limits = %q, want %q", got, want)
	}
	if got := limitArgs(Limits{}); len(got) != 0 {
		t.Errorf("no limits gave %q", got)
	}
}
