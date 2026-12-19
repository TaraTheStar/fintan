// SPDX-License-Identifier: AGPL-3.0-or-later

// Package apart does a piece of work in a process of its own, with a limit
// on its time and its memory that the kernel holds it to.
//
// It is for reading what somebody else wrote: a web page, a calendar. A
// short file can ask for endless work, by markup that allocates by a number
// it names or a rule that is stepped for ever, and the libraries that read
// them are not written to be stopped. Running out of memory, or of stack,
// ends a Go process whatever it catches, and here that is everybody's box.
// Done apart, what goes wrong is one file not read.
package apart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"
)

// Memory is the most a process apart may hold. An honest page or calendar
// as large as is ever fetched takes a fraction of it.
const Memory = 768 << 20

// ErrGivenUp is work that went past a limit, or failed.
var ErrGivenUp = errors.New("it is too large or too tangled to be read")

// Handle says what is done by the process called name. It is called from
// the init of the package whose work it is. When this process is the one
// started for it, it does the work and ends, and nothing of the program
// itself runs. Being in init and not among the program's commands is what
// lets the tests of any package start the same process.
func Handle(name string, work func(in io.Reader, out io.Writer) error) {
	if len(os.Args) != 1 || os.Args[0] != name {
		return
	}
	if err := bounded(); err != nil {
		os.Exit(1)
	}
	if err := work(os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func bounded() error {
	// The race detector reserves more than the limit before this runs.
	if RaceDetector {
		return nil
	}
	debug.SetMemoryLimit(Memory / 2)
	limit := syscall.Rlimit{Cur: Memory, Max: Memory}
	return syscall.Setrlimit(syscall.RLIMIT_DATA, &limit)
}

// Do has the process called name do its work on in, and returns what it
// wrote, at most most bytes of it. What is handed over goes in on its
// input and never as an argument, which anyone on the machine could see.
func Do(ctx context.Context, name string, in io.Reader, within time.Duration, most int) ([]byte, error) {
	self := "/proc/self/exe"
	if runtime.GOOS != "linux" {
		var err error
		if self, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	cmd := exec.CommandContext(ctx, self)
	cmd.Args = []string{name}
	// One core at most, and nothing of the daemon's but where the machine
	// is, which is what a time with no zone is read by.
	cmd.Env = []string{"GOMAXPROCS=1"}
	for _, k := range []string{"TZ", "ZONEINFO"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Stdin = in
	out := &bounds{most: most, full: cancel}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the process for it: %w", err)
	}
	if err := cmd.Wait(); err != nil && !out.cut {
		return nil, ErrGivenUp
	}
	return out.buf.Bytes(), nil
}

// bounds keeps the first most bytes and then has the process ended.
type bounds struct {
	buf  bytes.Buffer
	most int
	cut  bool
	full func()
}

func (b *bounds) Write(p []byte) (int, error) {
	if room := b.most - b.buf.Len(); len(p) > room {
		b.buf.Write(p[:room])
		if !b.cut {
			b.cut = true
			b.full()
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}
