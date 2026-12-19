// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The real thing: podman, a real container, the Manager above it. Containers
// are started only when asked for, as every test that needs something
// outside the repository is: FINTAN_TEST_PODMAN=1. FINTAN_TEST_IMAGE names
// another image than Alpine.

func realManager(t *testing.T, limits Limits) (*Manager, *Podman) {
	t.Helper()
	if os.Getenv("FINTAN_TEST_PODMAN") == "" {
		t.Skip("set FINTAN_TEST_PODMAN=1 to start containers")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skipf("podman not available: %v", err)
	}
	image := os.Getenv("FINTAN_TEST_IMAGE")
	if image == "" {
		image = "docker.io/library/alpine:3"
	}
	var b [4]byte
	rand.Read(b[:])
	p := &Podman{Box: "test" + hex.EncodeToString(b[:])}
	m := &Manager{Runner: p, Box: p.Box, Image: image, Limits: limits, Idle: time.Hour}
	t.Cleanup(func() {
		m.Close()
		// Whatever the test left, by any path out of it.
		m.Sweep(context.Background(), func(string, string) bool { return false })
		if left, _ := p.List(context.Background()); len(left) != 0 {
			t.Errorf("left on the machine after the test: %+v", left)
		}
		// The kept directories the test's people were given.
		out, _ := exec.Command("podman", "volume", "ls", "--quiet", "--filter", "label="+labelBox+"="+p.Box).Output()
		for _, v := range strings.Fields(string(out)) {
			exec.Command("podman", "volume", "rm", "--force", v).Run()
		}
	})
	return m, p
}

// archived is what a gzipped tar holds: each file's text, and where each
// link points.
func archived(t *testing.T, raw string) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeSymlink:
			out[h.Name] = "-> " + h.Linkname
		case tar.TypeReg:
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out[h.Name] = string(b)
		}
	}
}

// A file a persona looks at is one under the two directories a person is
// shown, wherever the name it was asked for by leads.
func TestRealFileIsReadOnlyFromInside(t *testing.T) {
	m, _ := realManager(t, Limits{})
	ctx := context.Background()
	run(t, m, key, `mkdir -p in "/work/a b" && printf inside > in/file && printf kept > /keep/file && printf odd > "/work/a b/-n \$HOME"
ln -s in/file link && ln -s /keep/file tokeep && ln -s /etc/passwd out && ln -s /etc outdir && ln -s /work/out twice && ln -s nowhere dangling
mkfifo pipe && printf 0123456789 > ten && ln -s /workother/x near && mkdir /workother && printf near > /workother/x`)
	for path, want := range map[string]string{
		"/work/in/file": "inside", "/keep/file": "kept", "/work/link": "inside", "/work/tokeep": "kept",
		"/work/a b/-n $HOME": "odd", "/work/ten": "0123456789",
	} {
		if b, err := m.GetInside(ctx, key, path, 10); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v", path, b, err)
		}
	}
	for path, want := range map[string]string{
		"/work/out": "leads out", "/work/outdir/passwd": "leads out", "/work/twice": "leads out", "/work/near": "leads out",
		"/work/dangling": "No such file", "/work/nothing": "No such file", "/work/in": "No such file", "/work/pipe": "No such file",
	} {
		if b, err := m.GetInside(ctx, key, path, 10); err == nil || !strings.Contains(err.Error(), want) || b != nil {
			t.Errorf("%s = %q, %v, want %q", path, b, err, want)
		}
	}
	if _, err := m.GetInside(ctx, key, "/work/ten", 9); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("a file one byte too large: %v", err)
	}
	// The programs that answer are the container's, and a command can have
	// put its own in their place.
	run(t, m, key, `rm /usr/bin/head && printf '#!/bin/sh\nexec yes' > /usr/bin/head && chmod +x /usr/bin/head`)
	if _, err := m.GetInside(ctx, key, "/work/ten", 1<<20); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("a container that never stops answering: %v", err)
	}
	if res := run(t, m, key, "echo still here"); res.Output != "still here\n" {
		t.Errorf("after it: %+v", res)
	}
}

func run(t *testing.T, m *Manager, k Key, command string) Result {
	t.Helper()
	res, err := m.Run(context.Background(), k, nil, command)
	if err != nil {
		t.Fatalf("Run(%q): %v", command, err)
	}
	return res
}

// A container kept for a conversation: made once, files there at the next
// command, stopped with its files kept, started again.
func TestRealContainerIsKept(t *testing.T) {
	m, p := realManager(t, Limits{})
	ctx := context.Background()
	name := m.Name(key)

	if res := run(t, m, key, "pwd; echo kept > note; cd /tmp; export X=1"); strings.TrimSpace(res.Output) != "/work" {
		t.Errorf("a command starts in %q, want /work", res.Output)
	}
	// Files carry; the directory and the environment do not.
	if res := run(t, m, key, `pwd; cat note; echo "X=$X"`); res.Output != "/work\nkept\nX=\n" {
		t.Errorf("second command saw %q", res.Output)
	}
	if res := run(t, m, key, "echo oops >&2; exit 3"); res.ExitCode != 3 || res.Output != "oops\n" {
		t.Errorf("a failing command gave %+v, want exit 3 with its output", res)
	}

	// Stopped while idle: nothing is running, and the files are there when
	// it is used again.
	run(t, m, key, "sleep 600 &")
	if err := p.Stop(ctx, name); err != nil {
		t.Fatal(err)
	}
	infos, _ := p.List(ctx)
	if len(infos) != 1 || infos[0].Running || infos[0].Person != "p1" || infos[0].Conversation != "c1" {
		t.Fatalf("after a stop the machine holds %+v", infos)
	}
	res := run(t, m, key, "cat note; ps -o comm | grep -c sleep")
	if res.Output != "kept\n1\n" {
		t.Errorf("after a stop and a start: %q, want the file and only the container's own sleep", res.Output)
	}

	if n, err := p.Written(ctx, name); err != nil || n <= 0 {
		t.Errorf("Written = %d, %v", n, err)
	}
	if err := m.Remove(ctx, key); err != nil {
		t.Fatal(err)
	}
	if infos, _ := p.List(ctx); len(infos) != 0 {
		t.Errorf("after removal the machine still holds %+v", infos)
	}
	// A new container for the same conversation starts with nothing.
	if res := run(t, m, key, "cat note 2>&1"); !strings.Contains(res.Output, "No such file") {
		t.Errorf("a file outlived its container: %q", res.Output)
	}
}

// A command that runs past its time is stopped, and so is everything it
// started. Ending the client alone would leave both running inside.
func TestRealCommandIsStoppedWithEverythingItStarted(t *testing.T) {
	m, p := realManager(t, Limits{})
	run(t, m, key, "echo kept > note")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	res, err := m.Run(ctx, key, nil, "echo before; sleep 300 & sleep 301")
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the command was not stopped: took %s", took)
	}
	if res.ExitCode != -1 || !strings.Contains(res.Output, "before") {
		t.Errorf("a stopped command gave %+v, want -1 and what it printed first", res)
	}
	infos, _ := p.List(context.Background())
	if len(infos) != 1 || infos[0].Running {
		t.Fatalf("after a stopped command the machine holds %+v, want the container stopped", infos)
	}
	// It comes back with its files and with nothing of the old command.
	if res := run(t, m, key, "cat note; ps -o args | grep -c 'sleep 30[01]'"); res.Output != "kept\n0\n" {
		t.Errorf("after a stopped command: %q", res.Output)
	}
}

// What a container is shown and what it reaches before any host is granted:
// nothing.
func TestRealContainerReachesAndSeesNothing(t *testing.T) {
	m, _ := realManager(t, Limits{})
	res := run(t, m, key, `ip route | grep -c default; cat /etc/resolv.conf 2>&1; wget -q -T 3 -O- http://1.1.1.1/ 2>&1; echo "rc=$?"; env | grep -ci proxy; hostname`)
	out := res.Output
	if !strings.HasPrefix(out, "0\n") {
		t.Errorf("the container has a default route:\n%s", out)
	}
	if !strings.Contains(out, "No such file") {
		t.Errorf("the container was given a resolver file:\n%s", out)
	}
	if strings.Contains(out, "rc=0") {
		t.Errorf("the container reached the network:\n%s", out)
	}
	if !strings.HasSuffix(out, "0\ncell\n") {
		t.Errorf("the container has a proxy in its environment, or the host's name:\n%s", out)
	}
	// Nothing of the host shows beyond its own mounts: this manager opens no
	// agent, so there are none.
	res = run(t, m, key, `grep -cE ' /(home|var/lib/fintan|run/user)' /proc/mounts`)
	if strings.TrimSpace(res.Output) != "0" {
		t.Errorf("something of the host is mounted: %q", res.Output)
	}
}

// Root inside is not the account outside, and two people's containers are
// two different host users.
func TestRealPeopleAreMappedApart(t *testing.T) {
	m, _ := realManager(t, Limits{})
	other := Key{Person: "p2", Conversation: "c1", Range: 1}
	a := strings.Fields(run(t, m, key, "id -u; cat /proc/self/uid_map").Output)
	b := strings.Fields(run(t, m, other, "id -u; cat /proc/self/uid_map").Output)
	// id, then one line of the map: inside, outside, size.
	if len(a) != 4 || len(b) != 4 || a[0] != "0" || b[0] != "0" {
		t.Fatalf("maps: %q and %q", a, b)
	}
	if a[2] == b[2] {
		t.Errorf("two people's containers share the host user %s", a[2])
	}
	if a[3] != "4096" || b[3] != "4096" {
		t.Errorf("ranges are %s and %s wide, want 4096", a[3], b[3])
	}
	// The outside id is counted in podman's own namespace, where 0 is the
	// account that holds podman.
	if a[2] == "0" || b[2] == "0" {
		t.Errorf("root in a container is the account that holds podman: %q %q", a, b)
	}
	// Each still installs and owns files as root would.
	if res := run(t, m, key, "adduser -D someone && touch /root/f && chown someone /root/f && echo ok"); !strings.Contains(res.Output, "ok") {
		t.Errorf("root inside cannot do root's work: %q", res.Output)
	}
}

func TestRealLimitsHold(t *testing.T) {
	m, _ := realManager(t, Limits{Memory: 64 << 20, Processes: 32, CPUs: 0.5, Disk: 8 << 20})
	res := run(t, m, key, "cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory.swap.max /sys/fs/cgroup/pids.max /sys/fs/cgroup/cpu.max")
	if res.Output != "67108864\n0\n32\n50000 100000\n" {
		t.Errorf("limits read back as %q", res.Output)
	}
	// One allocation past the ceiling is killed, and the container lives.
	if res := run(t, m, key, "dd if=/dev/zero of=/dev/null bs=200M count=1 2>&1"); res.ExitCode != 137 {
		t.Errorf("a 200 MB allocation under a 64 MB ceiling exited %d (%q), want 137", res.ExitCode, res.Output)
	}
	if res := run(t, m, key, `i=0; while [ $i -lt 100 ]; do sleep 5 & i=$((i+1)); done 2>&1 | grep -c "can't fork"`); strings.TrimSpace(res.Output) == "0" {
		t.Errorf("a hundred processes were started under a limit of 32")
	}
	// Disk is checked before a command and cannot stop one: the first
	// write goes through, and the next command is refused.
	run(t, m, key, "dd if=/dev/zero of=/work/big bs=1M count=16 2>/dev/null")
	_, err := m.Run(context.Background(), key, nil, "echo more")
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Errorf("a command ran in a container past its disk limit: %v", err)
	}
}

// What a daemon that died left: a running container whose conversation is
// open is stopped and kept, and one whose conversation is gone is removed.
func TestRealSweep(t *testing.T) {
	m, p := realManager(t, Limits{})
	ended := Key{Person: "p1", Conversation: "ended"}
	run(t, m, key, "echo kept > note")
	run(t, m, ended, "true")

	// A new daemon on the same box knows of neither.
	again := &Manager{Runner: p, Box: p.Box, Image: m.Image, Idle: time.Hour}
	defer again.Close()
	if err := again.Sweep(context.Background(), func(_, conv string) bool { return conv == "c1" }); err != nil {
		t.Fatal(err)
	}
	infos, _ := p.List(context.Background())
	if len(infos) != 1 || infos[0].Conversation != "c1" || infos[0].Running {
		t.Fatalf("after the sweep the machine holds %+v, want c1's container, stopped", infos)
	}
	if res := run(t, again, key, "cat note"); res.Output != "kept\n" {
		t.Errorf("the kept container lost its files: %q", res.Output)
	}
	// Another box on the same account is not this one's to sweep.
	stranger := &Manager{Runner: &Podman{Box: "someone-else"}, Box: "someone-else", Image: m.Image}
	stranger.Sweep(context.Background(), func(string, string) bool { return false })
	if infos, _ := p.List(context.Background()); len(infos) != 1 {
		t.Errorf("another box's sweep removed this one's container")
	}
}

// A person's kept directory: there in each of their conversations, written
// as their own user, not in another person's container, and still there
// when every container of theirs is gone.
func TestRealKeptDirectory(t *testing.T) {
	m, p := realManager(t, Limits{Kept: 1 << 20})
	ctx := context.Background()
	a1 := Key{Person: "p1", Conversation: "c1", Range: 1}
	a2 := Key{Person: "p1", Conversation: "c2", Range: 1}
	b1 := Key{Person: "p2", Conversation: "c1", Range: 2}
	t.Cleanup(func() {
		for _, person := range []string{"p1", "p2"} {
			exec.Command("podman", "volume", "rm", "--force", m.KeepName(person)).Run()
		}
	})

	res := run(t, m, a1, "stat -c '%u:%g' /keep; echo from c1 > /keep/note; echo mine > /work/own; ls /keep")
	if res.Output != "0:0\nnote\n" {
		t.Fatalf("the kept directory in the first conversation: %q", res.Output)
	}
	if res := run(t, m, a2, "cat /keep/note; ls /work"); res.Output != "from c1\n" {
		t.Errorf("in the same person's next conversation: %q", res.Output)
	}
	if res := run(t, m, b1, "ls -A /keep | wc -l; echo theirs > /keep/note; cat /keep/note"); res.Output != "0\ntheirs\n" {
		t.Errorf("in another person's container: %q", res.Output)
	}
	if res := run(t, m, a1, "cat /keep/note"); res.Output != "from c1\n" {
		t.Errorf("after another person wrote to theirs: %q", res.Output)
	}

	// A file goes in and comes out through the container, whatever is in
	// its name.
	body := strings.Repeat("0123456789abcdef", 4096)
	for _, path := range []string{"/work/in/a b.txt", "/keep/it's $HOME; `id` \"x\".txt", "/work/-rf"} {
		if err := m.Put(ctx, a1, path, strings.NewReader(body)); err != nil {
			t.Fatalf("Put %q: %v", path, err)
		}
		var out strings.Builder
		if err := m.Get(ctx, a1, path, &out); err != nil || out.String() != body {
			t.Errorf("Get %q: %d bytes, %v", path, out.Len(), err)
		}
	}
	var out strings.Builder
	if err := m.Get(ctx, a1, "/work/nothing-here", &out); err == nil {
		t.Error("a file that is not there was read")
	}
	list := func(folder string) string {
		t.Helper()
		l, err := m.Files(ctx, a1, folder)
		if err != nil {
			t.Fatalf("Files %q: %v", folder, err)
		}
		var paths []string
		for _, f := range l.Entries {
			if f.Folder {
				paths = append(paths, f.Path+"/")
			} else {
				paths = append(paths, f.Path)
			}
			if !f.Folder && f.Size == 0 || f.Modified == 0 {
				t.Errorf("%s is listed with size %d, modified %d", f.Path, f.Size, f.Modified)
			}
		}
		if l.More {
			paths = append(paths, "more")
		}
		slices.Sort(paths)
		return strings.Join(paths, "|")
	}
	odd := "/work/it's $(id) `id` \"x\"; y"
	if res := run(t, m, a1, "at="+quote(odd)+`; mkdir -p "$at/.git/objects" && cd "$at" && echo one > .git/objects/o && echo two > main.go && echo 3 > ./-n && ln -s /etc out && ln -s main.go link && ln -s /etc /work/away`); res.ExitCode != 0 {
		t.Fatal(res.Output)
	}
	for folder, want := range map[string]string{
		"/keep":       "/keep/it's $HOME; `id` \"x\".txt|/keep/note",
		"/work":       "/work/-rf|/work/in/|" + odd + "/|/work/own",
		"/work/in":    "/work/in/a b.txt",
		odd:           odd + "/-n|" + odd + "/.git/|" + odd + "/main.go",
		odd + "/.git": odd + "/.git/objects/",
		"/work/away":  "",
	} {
		if got := list(folder); got != want {
			t.Errorf("Files %q = %q, want %q", folder, got, want)
		}
	}
	for _, folder := range []string{"/work/nothing-here", "/work/own"} {
		if _, err := m.Files(ctx, a1, folder); !errors.Is(err, ErrNoFolder) {
			t.Errorf("Files %q: %v", folder, err)
		}
	}

	// A folder comes out whole, as one archive with the folder at its top.
	out.Reset()
	if err := m.GetFolder(ctx, a1, odd, &out); err != nil {
		t.Fatal(err)
	}
	top := strings.TrimPrefix(odd, "/work/")
	if got, want := archived(t, out.String()), map[string]string{top + "/.git/objects/o": "one\n", top + "/main.go": "two\n", top + "/-n": "3\n",
		top + "/out": "-> /etc", top + "/link": "-> main.go"}; !maps.Equal(got, want) {
		t.Errorf("the archive holds %q, want %q", got, want)
	}
	out.Reset()
	if err := m.GetFolder(ctx, a1, KeepPath, &out); err != nil || archived(t, out.String())["keep/note"] != "from c1\n" {
		t.Errorf("the kept directory as an archive: %v", err)
	}
	for _, folder := range []string{"/work/nothing-here", "/work/own", "/work/away"} {
		out.Reset()
		if err := m.GetFolder(ctx, a1, folder, &out); err == nil || !strings.Contains(err.Error(), "No such file") || out.Len() != 0 {
			t.Errorf("GetFolder %q: %v, %d bytes", folder, err, out.Len())
		}
	}

	// More than a listing holds: the folders are all still there, and it is
	// the oldest files that are left out.
	run(t, m, a1, `mkdir -p /work/many/sub && cd /work/many && i=0; while [ $i -lt 520 ]; do echo x > f$i; i=$((i+1)); done; touch -d '2020-01-01 00:00' f7; touch -d '2035-01-01 00:00' f9`)
	l, err := m.Files(ctx, a1, "/work/many")
	if err != nil || !l.More || len(l.Entries) != filesShown+1 || l.Entries[0].Path != "/work/many/sub" || l.Entries[1].Path != "/work/many/f9" {
		t.Errorf("a folder of 520 files: %d listed, more %v, %v", len(l.Entries), l.More, err)
	}
	if slices.ContainsFunc(l.Entries, func(f File) bool { return f.Path == "/work/many/f7" }) {
		t.Error("the oldest file was listed ahead of newer ones")
	}

	// Over its limit, commands are refused until it is emptied.
	run(t, m, a1, "dd if=/dev/zero of=/keep/big bs=1M count=2 2>/dev/null")
	if _, err := m.Run(ctx, a1, nil, "true"); !errors.Is(err, ErrKeepFull) {
		t.Fatalf("a command with the kept directory over its limit: %v", err)
	}

	// One file deleted from outside makes room again.
	if err := m.Delete(ctx, a1, "/keep/big"); err != nil {
		t.Fatal(err)
	}
	if res := run(t, m, a1, "ls /keep/big 2>&1; cat /keep/note"); !strings.Contains(res.Output, "No such file") || !strings.HasSuffix(res.Output, "from c1\n") {
		t.Errorf("after deleting the big file: %q", res.Output)
	}

	// So does a folder, read-only files of a repository's and all, and
	// nothing beside it or beyond a link in it goes too.
	kept := "/keep/it's $(id) -rf"
	if res := run(t, m, a1, "at="+quote(kept)+`; mkdir -p "$at/.git/objects" /keep/beside && echo mine > /keep/beside/f && ln -s /keep/beside "$at/link" && ln -s /keep/beside /keep/away &&
		dd if=/dev/zero of="$at/.git/objects/pack" bs=1M count=2 2>/dev/null && chmod 444 "$at/.git/objects/pack" && chmod 555 "$at/.git/objects"`); res.ExitCode != 0 {
		t.Fatal(res.Output)
	}
	if _, err := m.Run(ctx, a1, nil, "true"); !errors.Is(err, ErrKeepFull) {
		t.Fatalf("a command with a large folder kept: %v", err)
	}
	if err := m.DeleteFolder(ctx, a1, "/keep/away"); err == nil {
		t.Error("a link was deleted as a folder")
	}
	if err := m.DeleteFolder(ctx, a1, kept); err != nil {
		t.Fatal(err)
	}
	if res := run(t, m, a1, "cat /keep/beside/f /keep/note; ls /keep"); !strings.HasPrefix(res.Output, "mine\nfrom c1\n") || strings.Contains(res.Output, "-rf") {
		t.Errorf("after deleting the folder: %q", res.Output)
	}

	// It outlives its person's containers, and emptying needs none.
	for _, k := range []Key{a1, a2} {
		if err := m.Remove(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EmptyKeep(ctx, "p1", 1); err != nil {
		t.Fatal(err)
	}
	if res := run(t, m, a2, "ls -A /keep | wc -l"); res.Output != "0\n" {
		t.Errorf("after emptying: %q", res.Output)
	}
	if res := run(t, m, b1, "cat /keep/note"); res.Output != "theirs\n" {
		t.Errorf("emptying one person's took another's: %q", res.Output)
	}
	if err := m.EmptyKeep(ctx, "nobody", 5); err != nil {
		t.Errorf("emptying a kept directory that was never made: %v", err)
	}
	_ = p
}

// A run of a task has a container with nothing of its person's kept
// directory. A task given a directory of its own finds it at the next run
// and nowhere else, and it goes when the task does.
func TestRealTaskContainerKeepsOnlyWhatItsApprovalGave(t *testing.T) {
	m, _ := realManager(t, Limits{})
	ctx := context.Background()
	conv := Key{Person: "p1", Conversation: "c1", Range: 1}
	bare := Key{Person: "p1", Conversation: "r1", Range: 1, Task: 7}
	first := Key{Person: "p1", Conversation: "r2", Range: 1, Task: 8, TaskKeeps: true}
	second := Key{Person: "p1", Conversation: "r3", Range: 1, Task: 8, TaskKeeps: true}
	other := Key{Person: "p1", Conversation: "r4", Range: 1, Task: 9, TaskKeeps: true}

	run(t, m, conv, "echo private > /keep/note")
	if res := run(t, m, bare, "ls -d /keep 2>&1; echo scratch > /work/s; cat /work/s"); !strings.Contains(res.Output, "No such file") || !strings.HasSuffix(res.Output, "scratch\n") {
		t.Errorf("in a run given no directory: %q", res.Output)
	}
	if res := run(t, m, first, "ls -A /keep | wc -l; echo seen > /keep/state; echo gone > /work/s"); res.Output != "0\n" {
		t.Errorf("a task's own directory at its first run: %q", res.Output)
	}
	if err := m.Remove(ctx, first); err != nil {
		t.Fatal(err)
	}
	if res := run(t, m, second, "cat /keep/state; ls /work | wc -l"); res.Output != "seen\n0\n" {
		t.Errorf("at the task's next run: %q", res.Output)
	}
	if res := run(t, m, other, "ls -A /keep | wc -l"); res.Output != "0\n" {
		t.Errorf("another task of the same person sees: %q", res.Output)
	}
	if res := run(t, m, conv, "cat /keep/note; ls /keep"); res.Output != "private\nnote\n" {
		t.Errorf("its person's kept directory after the runs: %q", res.Output)
	}

	for _, k := range []Key{second, other, bare} {
		if err := m.Remove(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RemoveTaskKeep(ctx, "p1", 8); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveTaskKeep(ctx, "p1", 8); err != nil {
		t.Errorf("removing a directory that is already gone: %v", err)
	}
	if res := run(t, m, Key{Person: "p1", Conversation: "r5", Range: 1, Task: 8, TaskKeeps: true}, "ls -A /keep | wc -l"); res.Output != "0\n" {
		t.Errorf("after the task's directory was removed: %q", res.Output)
	}
}

// A secret handed to a command is there for that command and nowhere else
// on the machine: not in an argument of any process, not in the container's
// configuration, not in the next command. Whatever bytes it holds arrive
// whole, and it is cut from what the command printed.
func TestRealHandedSecretReachesOneCommandOnly(t *testing.T) {
	m, p := realManager(t, Limits{})
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1", Range: 1}
	plain := "s3cr3t-" + p.Box
	awkward := "it's $(touch /work/pwned) `id` \"q\"\nsecond line; echo $HOME"
	handed := []Var{{"TOKEN", plain}, {"AWKWARD", awkward}}

	// Its length and a digest say it arrived whole without printing it.
	sum := sha256.Sum256([]byte(awkward))
	res, err := m.RunWith(ctx, k, nil, handed, `printf %s "$AWKWARD" | sha256sum | cut -d' ' -f1; echo "token is $TOKEN"; ls /work | wc -l; cat; echo "input ended"`)
	if err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(sum[:]) + "\ntoken is [secret TOKEN]\n0\ninput ended\n"
	if res.Output != want {
		t.Errorf("the command printed %q, want %q", res.Output, want)
	}

	// While a command holds it, nothing outside the command's own process
	// shows it.
	done := make(chan Result, 1)
	go func() {
		r, _ := m.Runner.Exec(ctx, m.Name(k), nil, handed, `sleep 4; echo held`)
		done <- r
	}()
	time.Sleep(1500 * time.Millisecond)
	ps, _ := exec.Command("ps", "-eo", "args").Output()
	if strings.Contains(string(ps), plain) {
		t.Error("the value is in the arguments of a process on the machine")
	}
	inspect, _ := exec.Command("podman", "inspect", m.Name(k)).Output()
	if len(inspect) == 0 || strings.Contains(string(inspect), plain) {
		t.Errorf("the value is in the container's configuration, or it could not be read (%d bytes)", len(inspect))
	}
	if r := <-done; r.Output != "held\n" {
		t.Errorf("the command that held it printed %q", r.Output)
	}

	// The next command has none of it, in its variables or anywhere a
	// command can look.
	if res := run(t, m, k, `echo "token=[${TOKEN-unset}]"; grep -rl `+"'"+plain+"'"+` /work /tmp /proc/1/environ 2>/dev/null | wc -l`); res.Output != "token=[unset]\n0\n" {
		t.Errorf("the next command found %q", res.Output)
	}
}

// A container removed for going unused takes /work with it and leaves its
// person's kept directory, and the next command has a new one.
func TestRealUnusedContainerIsRemoved(t *testing.T) {
	m, p := realManager(t, Limits{})
	ctx := context.Background()
	run(t, m, key, "echo work > /work/a; echo keep > /keep/b; sleep 600 &")
	written := false
	if err := m.RemoveUnused(ctx, key, func() bool { return true }, func() error { written = true; return nil }); err != nil || !written {
		t.Fatalf("removed: %v, %v", written, err)
	}
	if left, err := p.List(ctx); err != nil || len(left) != 0 {
		t.Errorf("left: %+v, %v", left, err)
	}
	if res := run(t, m, key, "ls /work; cat /keep/b"); res.Output != "keep\n" {
		t.Errorf("the next command found %q", res.Output)
	}
}

// One more than may run at once stops the one idle longest, and its files
// are there when it is used again.
func TestRealContainersAtOnce(t *testing.T) {
	m, p := realManager(t, Limits{})
	m.AtOnce = 2
	ctx := context.Background()
	for _, c := range []string{"a", "b", "c", "d"} {
		run(t, m, talk(c), "echo "+c+" > /work/mine")
		n := 0
		infos, err := p.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range infos {
			if in.Running {
				n++
			}
		}
		if n > 2 {
			t.Errorf("after %s, %d are running", c, n)
		}
	}
	if res := run(t, m, talk("a"), "cat /work/mine"); res.Output != "a\n" {
		t.Errorf("the first found %q", res.Output)
	}
}

// A container's programs are what its commands have made of them. What the
// box runs in there for itself is neither believed nor listened to without
// end.
func TestRealContainerWithProgramsOfItsOwn(t *testing.T) {
	m, _ := realManager(t, Limits{Kept: 1 << 20})
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1"}
	run(t, m, k, `echo kept > /keep/f; cd /bin && rm -f rm du && printf '#!/bin/sh\nexec cat /dev/zero\n' > rm && printf '#!/bin/sh\necho 1 /keep\n' > du && chmod +x rm du`)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := m.Delete(dctx, k, "/keep/f"); err == nil {
		t.Error("a deletion that never ended was taken for one that worked")
	} else if len(err.Error()) > 2*errorKept {
		t.Errorf("the error is %d bytes", len(err.Error()))
	}
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 16<<20 {
		t.Errorf("%d MB were held of what it printed", grew>>20)
	}

	res, err := m.RunWith(ctx, k, nil, []Var{{"TOKEN", "s3cr3t-value"}}, `echo "Error: login failed for $TOKEN"; exit 255`)
	if strings.Contains(fmt.Sprint(res.Output, err), "s3cr3t-value") {
		t.Errorf("the secret came back: %q, %v", res.Output, err)
	}

	run(t, m, k, "dd if=/dev/zero of=/keep/big bs=1M count=2 2>/dev/null")
	if _, err := m.Run(ctx, k, nil, "true"); !errors.Is(err, ErrKeepFull) {
		t.Errorf("a container that says its kept directory is small was believed: %v", err)
	}
}
