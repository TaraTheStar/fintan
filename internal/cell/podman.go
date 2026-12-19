// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultBin is the container runtime. Only podman is wired.
const defaultBin = "podman"

// Labels every container and network this package makes carries. labelBox
// holds which box made it, so two boxes on one account, a test beside a real
// one, do not sweep each other's.
const (
	labelBox          = "fintan.box"
	labelPerson       = "fintan.person"
	labelConversation = "fintan.conversation"
)

// How long podman is given for each kind of work. Making a container can
// include pulling its image.
const (
	makeTimeout = 10 * time.Minute
	stepTimeout = 60 * time.Second
	// stopGrace is how long a stopped command's pipes are waited on.
	stopGrace = 10 * time.Second
)

// outputKept is how much of one command's output is held. A build log can be
// enormous, and all of it would otherwise sit in the daemon's memory.
//
// The same goes for everything else run inside a container, whose programs
// are whatever its commands have made of them, and for podman itself, whose
// list of containers is the longest thing it says.
const (
	outputKept = 256 * 1024
	errorKept  = 4 * 1024
	podmanKept = 16 << 20
)

// Podman is the Runner that drives podman on this machine, under the account
// the process runs as. It is driven through os/exec and nothing else, so the
// arguments it builds are the whole of what a container is allowed.
type Podman struct {
	// Bin is the runtime binary. Empty means podman.
	Bin string
	// Box says which box these containers belong to.
	Box string
	// Rootfs is the directory a forwarder runs from, made by
	// StageForwarder. Empty means no container can be given a network.
	Rootfs string
}

func (p *Podman) bin() string {
	if p.Bin == "" {
		return defaultBin
	}
	return p.Bin
}

// Available reports whether the runtime can be found, with an error that
// says what to do when it cannot. A box asked to run containers that cannot
// refuses to start; it never runs a command some other way.
func (p *Podman) Available() error {
	if _, err := exec.LookPath(p.bin()); err != nil {
		return fmt.Errorf("containers are configured but %q is not on PATH: install podman, or take the [containers] section out (%w)", p.bin(), err)
	}
	return nil
}

func networkOf(name string) string { return name + "-net" }

// NetworkArgs builds the arguments that make a container's network.
//
// --internal is the whole of having no network: such a network has no
// default route at all. That is not a rule that drops packets, which could
// be set wrongly, but a routing table with nothing in it. --disable-dns
// then leaves no resolver either. A container is on this network from its
// first command, because one made with no network at all cannot be given
// one later, and a conversation is granted its first host partway through.
// Until then nothing else is on it and nothing is reached.
//
// Each container has a network of its own, so no container can reach
// another.
func NetworkArgs(box string, spec Spec) []string {
	return []string{"network", "create", "--ignore", "--internal", "--disable-dns",
		"--label", labelBox + "=" + box, networkOf(spec.Name)}
}

// RunArgs builds the arguments that make and start a container. This is
// what a container is allowed, so it is kept flat:
//
//   - its own internal network, and no resolver file. Left alone, podman
//     copies the host's into the container, with the home network's search
//     domain and resolver address in it;
//   - its person's range of users, so that root inside is a host user that
//     owns nothing but that person's containers;
//   - the operator's limits on memory, processes and processor time;
//   - no new privileges, so nothing inside gains by running a setuid file;
//   - a command that only waits. What a persona runs arrives by Exec.
//
// One thing of the host is mounted: the directory of the SSH agent that
// signs for this container, read-only, holding a socket and nothing else.
// It is the only way ssh can be let use a key that is not in the container.
//
// No environment is set: what is put in
// a container's configuration is printed by `podman inspect` for as long as
// it lives.
func RunArgs(box string, spec Spec) []string {
	base := strconv.Itoa(1 + spec.Range*RangeSize)
	size := strconv.Itoa(RangeSize)
	args := []string{"run", "-d", "--name", spec.Name,
		"--label", labelBox + "=" + box,
		"--label", labelPerson + "=" + spec.Person,
		"--label", labelConversation + "=" + spec.Conversation,
		"--network", networkOf(spec.Name), "--dns", "none", "--no-hosts", "--hostname", "cell",
		"--uidmap", "0:" + base + ":" + size, "--gidmap", "0:" + base + ":" + size,
		"--security-opt", "no-new-privileges",
	}
	if spec.Keep != "" {
		args = append(args, "--volume", spec.Keep+":"+KeepPath)
	}
	if spec.Agent != "" {
		args = append(args, "--volume", spec.Agent+":"+AgentPath+":ro")
	}
	args = append(args, limitArgs(spec.Limits)...)
	return append(args, spec.Image, "sleep", "infinity")
}

// limitArgs are the limits a container is made with, and is given again
// each time it is started.
func limitArgs(l Limits) []string {
	var args []string
	if l.Memory > 0 {
		m := strconv.FormatInt(l.Memory, 10)
		// Swap is set to the same figure, which is no swap at all: otherwise
		// a container is allowed as much again on the disk the models read
		// from.
		args = append(args, "--memory", m, "--memory-swap", m)
	}
	if l.Processes > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(l.Processes))
	}
	if l.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(l.CPUs, 'f', -1, 64))
	}
	return args
}

// KeepPath is where a person's kept directory is in their containers, and
// WorkPath where a command starts.
const (
	KeepPath = "/keep"
	WorkPath = "/work"
)

// KeepArgs builds the arguments that make a person's kept directory: a
// volume owned by the first user of their range, which is root in each of
// their containers and nobody in anyone else's.
//
// It is a volume and not a directory of the box's because of who can read
// it. A directory the daemon made would belong to the account, which is no
// user at all inside a container mapped to a person's range; one the
// container can write belongs to that range, which the account cannot
// read. So the files stay where only their person's containers reach them,
// and the box hands one in or out through a container.
func KeepArgs(box string, spec Spec) []string {
	base := strconv.Itoa(1 + spec.Range*RangeSize)
	return []string{"volume", "create", "--ignore",
		"--label", labelBox + "=" + box, "--label", labelPerson + "=" + spec.Person,
		"--opt", "o=uid=" + base + ",gid=" + base, spec.Keep}
}

// inWork starts every command in /work, making it first. The command is
// handed over as an argument and never joined into this text, so nothing in
// it can change what runs around it.
const inWork = `mkdir -p /work && cd /work && exec sh -c "$1"`

// inWorkHanded is inWork for a command that is handed secrets. cat reads
// all of standard input, which is the text that sets them, and the command
// then finds its input at its end, as a command handed none does.
const inWorkHanded = `eval "$(cat)" && mkdir -p /work && cd /work && exec sh -c "$1"`

// ExecArgs builds the arguments that run one command. env is given with the
// command and is no part of the container, which is how a container learns
// of a network it was granted after it was made.
//
// handed says the command is handed secrets on its standard input. Nothing
// of them is here: these arguments are in front of every process on the
// machine.
func ExecArgs(name string, env []string, handed bool, command string) []string {
	args := []string{"exec"}
	wrapper := inWork
	if handed {
		// Without --interactive podman gives the command no input at all,
		// and it would run with none of what it was to be handed.
		args, wrapper = append(args, "--interactive"), inWorkHanded
	}
	for _, kv := range env {
		args = append(args, "--env", kv)
	}
	return append(args, name, "sh", "-c", wrapper, "sh", command)
}

// Ensure implements Runner.
func (p *Podman) Ensure(ctx context.Context, spec Spec) (string, error) {
	if err := spec.validate(); err != nil {
		return "", err
	}
	if err := p.ensure(ctx, spec); err != nil {
		return "", err
	}
	if spec.Socket == "" {
		return "", nil
	}
	return p.forward(ctx, spec.Name, spec.Socket)
}

func (p *Podman) ensure(ctx context.Context, spec Spec) error {
	out, err := p.run(ctx, stepTimeout, "container", "inspect", "-f", "{{.State.Running}}", spec.Name)
	if err == nil {
		if strings.TrimSpace(out) == "true" {
			return nil
		}
		// A container keeps the limits it was made with, and one made for a
		// long conversation outlives many changes to them. Whoever lowers a
		// limit means it for every container, so each is given the limits of
		// the day whenever it is started. Its image is another matter: that
		// is what its files were written on top of, and it keeps the one it
		// was made from until it is removed.
		if limits := limitArgs(spec.Limits); len(limits) > 0 {
			if out, err := p.run(ctx, stepTimeout, append(append([]string{"update"}, limits...), spec.Name)...); err != nil {
				return fmt.Errorf("give the container its limits: %w (%s)", err, out)
			}
		}
		if out, err := p.run(ctx, stepTimeout, "start", spec.Name); err != nil {
			return fmt.Errorf("start the container: %w (%s)", err, out)
		}
		return nil
	}
	if n, err := p.Ranges(ctx); err != nil {
		return err
	} else if spec.Range >= n {
		return ErrNoRange
	}
	if out, err := p.run(ctx, stepTimeout, NetworkArgs(p.Box, spec)...); err != nil {
		return fmt.Errorf("make the container's network: %w (%s)", err, out)
	}
	if spec.Keep != "" {
		if out, err := p.run(ctx, stepTimeout, KeepArgs(p.Box, spec)...); err != nil {
			return fmt.Errorf("make the kept directory: %w (%s)", err, out)
		}
	}
	if out, err := p.run(ctx, makeTimeout, RunArgs(p.Box, spec)...); err != nil {
		return fmt.Errorf("make the container: %w (%s)", err, out)
	}
	return nil
}

// Exec implements Runner.
//
// A command is ended by stopping its container. Ending the `podman exec`
// that started it is not enough: the command goes on running inside, with
// nothing left to stop it. The container starts again at the next command
// with its files as they were.
func (p *Podman) Exec(ctx context.Context, name string, env []string, handed []Var, command string) (Result, error) {
	text, err := preamble(handed)
	if err != nil {
		return Result{}, err
	}
	cmd := exec.CommandContext(ctx, p.bin(), ExecArgs(name, env, len(handed) > 0, command)...)
	if len(handed) > 0 {
		cmd.Stdin = strings.NewReader(text)
	}
	cmd.Cancel = func() error {
		// ctx is already done, so stopping has a deadline of its own.
		sctx, cancel := context.WithTimeout(context.Background(), stepTimeout)
		defer cancel()
		return p.Stop(sctx, name)
	}
	cmd.WaitDelay = stopGrace
	out := &capped{max: outputKept}
	cmd.Stdout = out
	cmd.Stderr = out
	err = cmd.Run()
	res := Result{Output: out.String(), Truncated: out.cut}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		// Stopped. What it wrote first is kept: it is evidence of how far
		// it got.
		res.ExitCode = -1
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		// podman's own failures share their exit codes with a command's.
		// One is told apart by the word podman's errors open with.
		if (ee.ExitCode() == 125 || ee.ExitCode() == 255) && strings.HasPrefix(res.Output, "Error:") {
			// A command can print the same and end the same, so what is
			// said is still a command's output.
			return Result{}, fmt.Errorf("run the command: %s", firstOf(res.Output, errorKept))
		}
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return Result{}, fmt.Errorf("run the command: %w", err)
}

// The path is handed over as an argument and never joined into the text, so
// nothing in a file's name can change what runs.
const (
	putScript = `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`
	getScript = `cat -- "$1"`
	// Where the file really is decides, whatever name led there. Only a
	// plain file is read: a pipe would never end.
	getInsideScript = `if ! [ -e "$1" ]; then echo "$1: No such file" >&2; exit 1; fi
f=$(readlink -f -- "$1")
case "$f" in
` + WorkPath + `/*|` + KeepPath + `/*) ;;
*) echo "$1 is a link that leads out of ` + WorkPath + ` and ` + KeepPath + `" >&2; exit 1 ;;
esac
if ! [ -f "$f" ]; then echo "$1: No such file" >&2; exit 1; fi
exec head -c "$2" -- "$f"`
	// A folder that is a link would be written out as the link.
	getFolderScript = `if [ -L "$1" ] || ! [ -d "$1" ]; then echo "$1: No such file or directory" >&2; exit 1; fi
exec tar -c -z -f - -C "$(dirname -- "$1")" -- "$(basename -- "$1")"`
)

// Put implements Runner.
func (p *Podman) Put(ctx context.Context, name, path string, r io.Reader) error {
	cmd := exec.CommandContext(ctx, p.bin(), "exec", "-i", name, "sh", "-c", putScript, "sh", path)
	cmd.Stdin = r
	out := &capped{max: errorKept}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write the file: %w (%s)", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// Get implements Runner.
func (p *Podman) Get(ctx context.Context, name, path string, w io.Writer) error {
	return p.read(ctx, name, getScript, path, w)
}

// GetInside implements Runner.
func (p *Podman) GetInside(ctx context.Context, name, path string, most int64, w io.Writer) error {
	return p.read(ctx, name, getInsideScript, path, w, strconv.FormatInt(most, 10))
}

// GetFolder implements Runner.
func (p *Podman) GetFolder(ctx context.Context, name, path string, w io.Writer) error {
	return p.read(ctx, name, getFolderScript, path, w)
}

func (p *Podman) read(ctx context.Context, name, script, path string, w io.Writer, more ...string) error {
	cmd := exec.CommandContext(ctx, p.bin(), append([]string{"exec", name, "sh", "-c", script, "sh", path}, more...)...)
	errs := &capped{max: errorKept}
	cmd.Stdout, cmd.Stderr = w, errs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("read the file: %w (%s)", err, strings.TrimSpace(errs.String()))
	}
	return nil
}

// Delete implements Runner.
func (p *Podman) Delete(ctx context.Context, name, path string) error {
	if out, err := p.runKeeping(ctx, errorKept, stepTimeout, "exec", name, "sh", "-c", `rm -f -- "$1"`, "sh", path); err != nil {
		return fmt.Errorf("delete the file: %w (%s)", err, out)
	}
	return nil
}

// DeleteFolder implements Runner. A link to a folder is not one: what is
// deleted is what its person was shown.
func (p *Podman) DeleteFolder(ctx context.Context, name, path string) error {
	const script = `if [ -L "$1" ]; then echo "that is a link" >&2; exit 1; fi; rm -rf -- "$1"`
	if out, err := p.runKeeping(ctx, errorKept, makeTimeout, "exec", name, "sh", "-c", script, "sh", path); err != nil {
		return fmt.Errorf("delete the folder: %w (%s)", err, out)
	}
	return nil
}

// RemoveKeep implements Runner.
func (p *Podman) RemoveKeep(ctx context.Context, keep string) error {
	if out, err := p.run(ctx, stepTimeout, "volume", "rm", "--force", keep); err != nil && !strings.Contains(out, "no such volume") {
		return fmt.Errorf("remove the kept directory: %w (%s)", err, out)
	}
	return nil
}

// EmptyKeep implements Runner. It runs in a container of its own, made for
// this and gone after, so it works with none of its person's running.
func (p *Podman) EmptyKeep(ctx context.Context, spec Spec) error {
	if spec.Keep == "" {
		return nil
	}
	if out, err := p.run(ctx, stepTimeout, "volume", "exists", spec.Keep); err != nil {
		if out == "" {
			return nil // there is none, so it holds nothing
		}
		return fmt.Errorf("look for the kept directory: %w (%s)", err, out)
	}
	base := strconv.Itoa(1 + spec.Range*RangeSize)
	size := strconv.Itoa(RangeSize)
	out, err := p.run(ctx, makeTimeout, "run", "--rm", "--network", "none",
		"--uidmap", "0:"+base+":"+size, "--gidmap", "0:"+base+":"+size,
		"--security-opt", "no-new-privileges",
		"--volume", spec.Keep+":"+KeepPath, spec.Image,
		"find", KeepPath, "-mindepth", "1", "-delete")
	if err != nil {
		return fmt.Errorf("empty the kept directory: %w (%s)", err, out)
	}
	return nil
}

// Stop implements Runner. No time is given to finish: what waits as the
// container's first process ignores the signal that asks it to.
func (p *Podman) Stop(ctx context.Context, name string) error {
	if out, err := p.run(ctx, stepTimeout, "stop", "--ignore", "--time", "0", name, forwarderOf(name)); err != nil {
		return fmt.Errorf("stop the container: %w (%s)", err, out)
	}
	return nil
}

// Remove implements Runner.
func (p *Podman) Remove(ctx context.Context, name string) error {
	if out, err := p.run(ctx, stepTimeout, "container", "rm", "--force", "--ignore", "--time", "0", name, forwarderOf(name)); err != nil {
		return fmt.Errorf("remove the container: %w (%s)", err, out)
	}
	// The network can go only once the container is off it, and podman is
	// briefly slow to let go.
	var out string
	var err error
	for range 5 {
		if out, err = p.run(ctx, stepTimeout, "network", "rm", "--force", networkOf(name)); err == nil || strings.Contains(out, "network not found") {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("remove the container's network: %w (%s)", err, out)
}

// List implements Runner. A network or a forwarder with no container of
// its name is listed too, as something stopped that belongs to nobody: a daemon that
// died between making a network and its container leaves one.
func (p *Podman) List(ctx context.Context) ([]Info, error) {
	filter := "label=" + labelBox + "=" + p.Box
	out, err := p.run(ctx, stepTimeout, "ps", "--all", "--filter", filter, "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("list containers: %w (%s)", err, out)
	}
	var cs []struct {
		Names  []string
		Labels map[string]string
		State  string
	}
	if err := json.Unmarshal([]byte(out), &cs); err != nil {
		return nil, fmt.Errorf("read podman's list of containers: %w", err)
	}
	var infos []Info
	seen := map[string]bool{}
	var forwarders []string
	for _, c := range cs {
		if len(c.Names) == 0 {
			continue
		}
		if of := c.Labels[labelForwarder]; of != "" {
			forwarders = append(forwarders, of)
			continue
		}
		seen[c.Names[0]] = true
		infos = append(infos, Info{Name: c.Names[0], Person: c.Labels[labelPerson],
			Conversation: c.Labels[labelConversation], Running: c.State == "running"})
	}
	out, err = p.run(ctx, stepTimeout, "network", "ls", "--filter", filter, "--format", "{{.Name}}")
	if err != nil {
		return nil, fmt.Errorf("list networks: %w (%s)", err, out)
	}
	for _, n := range strings.Fields(out) {
		if name, ok := strings.CutSuffix(n, "-net"); ok {
			forwarders = append(forwarders, name)
		}
	}
	// A forwarder or a network whose container is gone belongs to nobody.
	for _, name := range forwarders {
		if !seen[name] {
			seen[name] = true
			infos = append(infos, Info{Name: name})
		}
	}
	return infos, nil
}

// Written implements Runner.
func (p *Podman) Written(ctx context.Context, name string) (int64, error) {
	out, err := p.run(ctx, stepTimeout, "container", "inspect", "--size", "-f", "{{.SizeRw}}", name)
	if err != nil {
		return 0, fmt.Errorf("measure the container: %w (%s)", err, out)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("measure the container: podman answered %q", out)
	}
	return n, nil
}

// Kept implements Runner. The measuring is done here, as the users the
// volume belongs to, and not in a container: what is in there is whatever
// its commands have put there, the program that measures included.
func (p *Podman) Kept(ctx context.Context, keep string) (int64, error) {
	at, err := p.run(ctx, stepTimeout, "volume", "inspect", "-f", "{{.Mountpoint}}", keep)
	if err != nil {
		return 0, fmt.Errorf("find the kept directory: %w (%s)", err, at)
	}
	out, err := p.run(ctx, stepTimeout, "unshare", "du", "-sk", "--", at)
	// A file deleted while it was being measured is an error to du, which
	// still says what it counted, last.
	size, _, _ := strings.Cut(out[strings.LastIndexByte(out, '\n')+1:], "\t")
	kb, perr := strconv.ParseInt(size, 10, 64)
	if perr != nil {
		return 0, fmt.Errorf("measure the kept directory: %w (%s)", err, firstOf(out, errorKept))
	}
	return kb * 1024, nil
}

var ranges struct {
	sync.Mutex
	n map[string]int
}

// Ranges implements Runner. It reads how many users and groups the account
// may hand out from the mapping podman itself would use, and keeps the
// answer: it changes only when somebody edits the account.
func (p *Podman) Ranges(ctx context.Context) (int, error) {
	ranges.Lock()
	defer ranges.Unlock()
	if n, ok := ranges.n[p.bin()]; ok {
		return n, nil
	}
	n := -1
	for _, f := range []string{"/proc/self/uid_map", "/proc/self/gid_map"} {
		out, err := p.run(ctx, stepTimeout, "unshare", "cat", f)
		if err != nil {
			return 0, fmt.Errorf("read the account's range of users: %w (%s)", err, out)
		}
		if got := subordinate(out) / RangeSize; n < 0 || got < n {
			n = got
		}
	}
	if ranges.n == nil {
		ranges.n = map[string]int{}
	}
	ranges.n[p.bin()] = n
	return n, nil
}

// subordinate counts the ids a mapping hands out beyond the account's own,
// which is the one mapped at zero. They have to be one unbroken run from 1,
// since a person's range is found by counting from there.
func subordinate(idMap string) int {
	next := 1
	for _, line := range strings.Split(idMap, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		inside, err1 := strconv.Atoi(f[0])
		size, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || inside != next {
			continue
		}
		next += size
	}
	return next - 1
}

func (p *Podman) run(ctx context.Context, limit time.Duration, args ...string) (string, error) {
	return p.runKeeping(ctx, podmanKept, limit, args...)
}

// runKeeping is run for something that may print without end.
func (p *Podman) runKeeping(ctx context.Context, most int, limit time.Duration, args ...string) (string, error) {
	step, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(step, p.bin(), args...)
	out := &capped{max: most}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = stopGrace
	err := cmd.Run()
	if err != nil && ctx.Err() == nil && errors.Is(step.Err(), context.DeadlineExceeded) {
		// Said as what it was, for the callers that answer a step that ran
		// out of time differently from one that failed.
		err = fmt.Errorf("%w: %w", ErrSlow, err)
	}
	return strings.TrimSpace(out.String()), err
}

// ErrSlow is in the error of a step that was stopped for taking longer than
// it may.
var ErrSlow = errors.New("it took too long")

// firstOf is the start of s, without splitting a character.
func firstOf(s string, most int) string {
	if s = strings.TrimSpace(s); len(s) > most {
		s = strings.ToValidUTF8(s[:most], "")
	}
	return s
}

// capped keeps the first max bytes written to it and counts nothing more. It
// always reports the whole write as taken, so the command is never blocked
// or failed by what it prints.
type capped struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
	cut bool
}

func (c *capped) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room >= len(b) {
		c.buf.Write(b)
	} else {
		if room > 0 {
			c.buf.Write(b[:room])
		}
		c.cut = true
	}
	return len(b), nil
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

var _ Runner = (*Podman)(nil)
