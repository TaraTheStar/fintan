// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recordingShell stands where a conversation's container would. It proves
// the dispatch, and that the tool runs nothing itself.
type recordingShell struct {
	got string
	res ShellResult
	err error
}

func (r *recordingShell) RunShell(_ context.Context, command string) (ShellResult, error) {
	r.got = command
	return r.res, r.err
}

func TestShellRoutesThroughContextShell(t *testing.T) {
	rec := &recordingShell{res: ShellResult{Output: "from the container\n"}}
	res, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "id"}, &Context{Shell: rec})
	if err != nil {
		t.Fatal(err)
	}
	if rec.got != "id" {
		t.Errorf("shell received %q, want %q", rec.got, "id")
	}
	if res.LLMOutput != "from the container" {
		t.Errorf("LLMOutput = %q, want the shell's output", res.LLMOutput)
	}
}

// A non-zero exit is a result, not a tool error: the model gets the code and
// output back and decides what to do.
func TestShellNonZeroExitIsResult(t *testing.T) {
	rec := &recordingShell{res: ShellResult{Output: "oops\n", ExitCode: 3}}
	res, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "false"}, &Context{Shell: rec})
	if err != nil {
		t.Fatalf("non-zero exit should not be a tool error: %v", err)
	}
	if !strings.Contains(res.LLMOutput, "exit 3") || !strings.Contains(res.LLMOutput, "oops") {
		t.Errorf("LLMOutput = %q, want it to note exit 3 and carry the output", res.LLMOutput)
	}
	rec.res = ShellResult{ExitCode: 1}
	res, _ = (ShellTool{}).Run(context.Background(), map[string]any{"command": "false"}, &Context{Shell: rec})
	if res.LLMOutput != "(exit 1, no output)" {
		t.Errorf("LLMOutput = %q for a silent failure", res.LLMOutput)
	}
}

// A command that could not be run at all is an error, distinct from one that
// ran and failed.
func TestShellCannotRunIsError(t *testing.T) {
	rec := &recordingShell{err: errors.New("no container could be made")}
	_, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "true"}, &Context{Shell: rec})
	if err == nil || !strings.Contains(err.Error(), "no container could be made") {
		t.Fatalf("err = %v, want the runner's", err)
	}
}

// slowShell prints, then waits for its context as a hung command would.
type slowShell struct{}

func (slowShell) RunShell(ctx context.Context, _ string) (ShellResult, error) {
	<-ctx.Done()
	return ShellResult{Output: "before\n", ExitCode: -1}, nil
}

// A command that outlives its bound is stopped and reported to the model as
// a timeout, with what it printed first, and not left to hold the turn open.
func TestShellTimesOut(t *testing.T) {
	tc := &Context{Shell: slowShell{}, ShellTimeout: 100 * time.Millisecond}
	start := time.Now()
	res, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "sleep 30"}, tc)
	if err != nil {
		t.Fatalf("a timeout is a result, not an error: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the command was not stopped: took %s", took)
	}
	if !strings.Contains(res.LLMOutput, "timed out after 100ms") || !strings.Contains(res.LLMOutput, "before") {
		t.Errorf("LLMOutput = %q, want the timeout note and the output so far", res.LLMOutput)
	}
}

// A turn that is stopped is not a command that took too long.
func TestShellStoppedTurnIsNotATimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	res, err := (ShellTool{}).Run(ctx, map[string]any{"command": "sleep 30"}, &Context{Shell: slowShell{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.LLMOutput, "timed out") {
		t.Errorf("LLMOutput = %q; the turn was stopped, the command did not time out", res.LLMOutput)
	}
}

func TestShellOutputIsCut(t *testing.T) {
	rec := &recordingShell{res: ShellResult{Output: strings.Repeat("x", 3*shellOutputCap)}}
	res, _ := (ShellTool{}).Run(context.Background(), map[string]any{"command": "yes"}, &Context{Shell: rec})
	if len(res.LLMOutput) > shellOutputCap+64 || !strings.HasSuffix(res.LLMOutput, "(output truncated)") {
		t.Errorf("the model was sent %d bytes, uncut or unmarked", len(res.LLMOutput))
	}
	// A small window cuts sooner.
	res, _ = (ShellTool{}).Run(context.Background(), map[string]any{"command": "yes"}, &Context{Shell: rec, ResultBudget: 100})
	if len(res.LLMOutput) > 164 {
		t.Errorf("the model was sent %d bytes against a budget of 100", len(res.LLMOutput))
	}
	// What the runner itself cut is said too.
	rec.res = ShellResult{Output: "start", Truncated: true}
	res, _ = (ShellTool{}).Run(context.Background(), map[string]any{"command": "yes"}, &Context{Shell: rec})
	if !strings.HasSuffix(res.LLMOutput, "(output truncated)") {
		t.Errorf("LLMOutput = %q does not say the output was cut", res.LLMOutput)
	}
}

// With no container bound the tool says so and runs nothing. There is no
// other place for a command to go.
func TestShellWithoutAContainerRunsNothing(t *testing.T) {
	for _, tc := range []*Context{nil, {}} {
		res, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "id"}, tc)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.LLMOutput, "no container") {
			t.Errorf("LLMOutput = %q, want it to say there is no container", res.LLMOutput)
		}
	}
}

// Nothing a persona runs, runs on the host. A shell tool could fall back to
// the daemon's own process when no container was bound; this package cannot,
// because it has no means of starting a process. If someone later imports
// one to make a tool convenient, this fails and names the file.
func TestNoCommandRunsOnTheHost(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if path == "os/exec" || path == "syscall" || strings.HasSuffix(path, "/internal/cell") {
				t.Errorf("%s imports %q: a tool could start a process or a container of its own choosing", f, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no source files were read; this test would pass for the wrong reason")
	}
}

// crowdedShell has room only after a while.
type crowdedShell struct {
	recordingShell
	wait     time.Duration
	released bool
	err      error
}

func (c *crowdedShell) WaitShell(ctx context.Context) (func(), error) {
	time.Sleep(c.wait)
	return func() { c.released = true }, c.err
}

func (c *crowdedShell) RunShell(ctx context.Context, command string) (ShellResult, error) {
	if c.released {
		return ShellResult{}, errors.New("the room was let go before the command")
	}
	if ctx.Err() != nil {
		return ShellResult{}, errors.New("the wait was counted against the command")
	}
	return c.recordingShell.RunShell(ctx, command)
}

// Waiting for others is no part of a command's time.
func TestShellWaitsBeforeItsTimeBegins(t *testing.T) {
	sh := &crowdedShell{recordingShell: recordingShell{res: ShellResult{Output: "ran"}}, wait: 80 * time.Millisecond}
	tc := &Context{Shell: sh, ShellTimeout: 40 * time.Millisecond}
	res, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "x"}, tc)
	if err != nil || !strings.Contains(res.LLMOutput, "ran") || !sh.released {
		t.Errorf("%+v, %v, released %v", res, err, sh.released)
	}
	sh.err = errors.New("in use")
	if _, err := (ShellTool{}).Run(context.Background(), map[string]any{"command": "x"}, tc); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("with no room: %v", err)
	}
}
