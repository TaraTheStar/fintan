// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ShellResult is the outcome of a command: what it wrote, standard output
// and error together, and its exit code. A non-zero exit is a result and not
// an error. The tool reports it and the model decides what to do, so a
// ShellRunner returns an error only when the command could not be run at
// all.
type ShellResult struct {
	Output string
	// Truncated says Output is only the start of what the command wrote.
	Truncated bool
	ExitCode  int
	// Note is what the box has to say about the command, in its own words:
	// that the container tried a host it has not been given. It is put in
	// front of what the command printed, where nothing the command prints
	// can stand.
	Note string
}

// ShellRunner runs a command for the shell tool. It is the seam that says
// where the command runs without the tool knowing, and there is one answer:
// in the container of the conversation the runner was bound to. Nothing in
// this package runs a command itself, and nothing can be made to
// (TestNoCommandRunsOnTheHost).
type ShellRunner interface {
	RunShell(ctx context.Context, command string) (ShellResult, error)
}

// ShellWaiter is a ShellRunner whose commands may have to wait for room to
// run. It is waited for before a command's time begins, so that a command
// is not cut short for others' having been slow.
type ShellWaiter interface {
	// WaitShell returns once there is room, which is held until release is
	// called.
	WaitShell(ctx context.Context) (release func(), err error)
}

// FileReader is a ShellRunner whose container's files can be read without a
// command.
type FileReader interface {
	// ReadFile returns a file under /work or /keep, and refuses one that a
	// link leads to anywhere else or that is larger than most bytes.
	ReadFile(ctx context.Context, path string, most int64) ([]byte, error)
}

// NetworkAsker is a ShellRunner whose container can be given hosts to
// reach. Asking grants nothing: it puts the hosts in front of the
// conversation's person, whose touch is the only thing that does.
type NetworkAsker interface {
	// AskNetwork files hosts for their person's answer and says how things
	// stand: what the container may reach now and what is waiting.
	AskNetwork(hosts []string) (NetworkState, error)
}

// NetworkState is what a conversation's container may reach and what is
// waiting for its person. Hosts are written as a person reads them.
type NetworkState struct {
	Granted []string
	Waiting []string
	// Refused is each host asked for just now that cannot be asked for,
	// with the reason.
	Refused []string
	// Variables names the secrets each command is handed, by the variable
	// it reads each from.
	Variables []string
	// Logins is each host the container is signed in to without holding
	// the login.
	Logins []string
	// SSH is each user and host it is signed in to over SSH, the same way.
	SSH []string
}

// shellOutputCap bounds what one command's output sends back to the model.
// A build log or a `find` can be enormous; the model needs enough to act on.
const shellOutputCap = 8 * 1024

// DefaultShellTimeout bounds one command when the Context names no other
// limit. A command with no bound holds its turn open for as long as it
// hangs.
const DefaultShellTimeout = 10 * time.Minute

// ShellTool runs a command in the conversation's container. It is offered
// only to a conversation whose person the operator has given containers.
type ShellTool struct{}

func (ShellTool) Name() string { return "shell" }
func (ShellTool) Description() string {
	return "Run a command in this conversation's container and return what it printed and its exit code. " +
		"It runs with `sh -c` and nobody can answer a prompt. Each command starts in /work with a fresh " +
		"environment: only files carry from one command to the next."
}
func (ShellTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{"type": "string", "description": "The command to run"},
		},
		"required": []string{"command"},
	}
}

func (ShellTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	command, err := strArg(args, "command")
	if err != nil {
		return Result{}, err
	}
	if tc == nil || tc.Shell == nil {
		return Result{LLMOutput: "There is no container in this conversation; nothing was run."}, nil
	}
	timeout := DefaultShellTimeout
	if tc.ShellTimeout > 0 {
		timeout = tc.ShellTimeout
	}
	limit := shellOutputCap
	if tc.ResultBudget > 0 && tc.ResultBudget < limit {
		limit = tc.ResultBudget
	}
	if w, ok := tc.Shell.(ShellWaiter); ok {
		release, err := w.WaitShell(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("run command: %w", err)
		}
		defer release()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := tc.Shell.RunShell(runCtx, command)
	// Only the deadline this call set counts as a timeout. A cancelled
	// parent is the turn being stopped, which is not the command's doing.
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	if timedOut {
		// Told to the model as a result and not raised as an error: it can
		// act on "that took too long", and whatever the command printed
		// before it was stopped is evidence.
		// What the box has to say comes first, as it does for a command that
		// ended by itself.
		note := strings.TrimPrefix(res.Note+"\n", "\n") + fmt.Sprintf("(timed out after %s and was stopped, with everything else running in the container)", timeout)
		out := strings.TrimRight(res.Output, "\n")
		full := note
		if out != "" {
			full = note + "\n" + out
		}
		llm := full
		if len(out) > limit {
			llm = note + "\n" + out[:limit] + "\n…(output truncated)"
		}
		return Result{LLMOutput: llm, FullOutput: full}, nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("run command: %w", err)
	}
	llm, full := shellLLMOutput(res, limit), shellFullOutput(res)
	if res.Note != "" {
		llm, full = res.Note+"\n"+llm, res.Note+"\n"+full
	}
	return Result{LLMOutput: llm, FullOutput: full}, nil
}

// AskNetworkTool asks the conversation's person to let its container reach
// hosts. It is offered beside the shell and does nothing without one.
type AskNetworkTool struct{}

// AskNetworkToolName is the tool's name, for a registry that offers it.
const AskNetworkToolName = "ask_network"

func (AskNetworkTool) Name() string { return AskNetworkToolName }
func (AskNetworkTool) Description() string {
	return "Ask your person to let this conversation's container reach hosts on the network, and learn which it " +
		"may reach now. The container starts with none. Asking opens nothing: your person sees the hosts in " +
		"the page and approves them with their passkey, or does not. Name every host a job needs in one call, " +
		"so they are asked once. Call it with no hosts to see how things stand."
}
func (AskNetworkTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"hosts": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Host names, each one exact: pypi.org, files.pythonhosted.org. HTTPS on port 443 unless written host:port. No wildcards, no paths.",
			},
		},
	}
}

func (AskNetworkTool) Run(_ context.Context, args map[string]any, tc *Context) (Result, error) {
	var asker NetworkAsker
	if tc != nil && tc.Shell != nil {
		asker, _ = tc.Shell.(NetworkAsker)
	}
	if asker == nil {
		return Result{LLMOutput: "There is no container in this conversation that could be given a network."}, nil
	}
	var hosts []string
	if raw, ok := args["hosts"].([]any); ok {
		for _, h := range raw {
			if str, ok := h.(string); ok && strings.TrimSpace(str) != "" {
				hosts = append(hosts, str)
			}
		}
	}
	st, err := asker.AskNetwork(hosts)
	if err != nil {
		return Result{}, err
	}
	var b strings.Builder
	list := func(label string, hs []string, none string) {
		if len(hs) == 0 {
			if none != "" {
				b.WriteString(none + "\n")
			}
			return
		}
		b.WriteString(label + strings.Join(hs, ", ") + "\n")
	}
	list("The container may reach: ", st.Granted, "The container may reach nothing yet.")
	list("Waiting for your person to approve in the page: ", st.Waiting, "")
	list("Not asked for: ", st.Refused, "")
	if note := SecretsNote(st.Variables, st.Logins, st.SSH); note != "" {
		b.WriteString(note + "\n")
	}
	if len(st.Waiting) > 0 {
		b.WriteString("Nothing waiting is reachable until they approve it. Say what you are waiting for and why, in your own words, and stop or carry on with what needs no network.")
	}
	out := strings.TrimSpace(b.String())
	return Result{LLMOutput: out, FullOutput: out}, nil
}

// SecretsNote tells a persona of the secrets its container was given:
// those handed to each command as variables, and the hosts it is signed in
// to without holding the login, over HTTPS and over SSH. It is empty when
// there are none.
func SecretsNote(variables, logins, ssh []string) string {
	var lines []string
	if len(logins) > 0 {
		lines = append(lines, "The container is signed in to "+strings.Join(logins, ", ")+" as your person, over HTTPS. "+
			"The login is added to each request outside the container: send none of your own, do not look for one, and do not configure one. "+
			"If such a host answers that you are not allowed, the login lacks that right, so say so.")
	}
	if len(ssh) > 0 {
		lines = append(lines, "The container is signed in over SSH as "+strings.Join(ssh, ", ")+". "+
			"ssh, and git over ssh, use the key with nothing set up: install openssh-client and use that user and host. "+
			"The key is held outside the container and signs in there only, so do not look for it, make one, or change ssh's configuration.")
	}
	if len(variables) > 0 {
		names := make([]string, len(variables))
		for i, v := range variables {
			names[i] = "$" + v
		}
		lines = append(lines, "Each command is handed these secrets of your person's as variables: "+strings.Join(names, ", ")+
			". Use them where they are needed and nowhere else. Never print one, write one to a file, or send one anywhere but the host it signs in to.")
	}
	return strings.Join(lines, "\n")
}

// shellLLMOutput frames the result for the model: the output, cut to limit,
// with the exit code in front when it is not zero, so a failure is
// unmistakable even when the command printed nothing.
func shellLLMOutput(res ShellResult, limit int) string {
	out := strings.TrimRight(res.Output, "\n")
	if len(out) > limit {
		out = out[:limit] + "\n…(output truncated)"
	} else if res.Truncated {
		out += "\n…(output truncated)"
	}
	if res.ExitCode != 0 {
		if out == "" {
			return fmt.Sprintf("(exit %d, no output)", res.ExitCode)
		}
		return fmt.Sprintf("(exit %d)\n%s", res.ExitCode, out)
	}
	if out == "" {
		return "(exit 0, no output)"
	}
	return out
}

// shellFullOutput is what is kept: everything the runner held of the output,
// with the exit code noted when it is not zero.
func shellFullOutput(res ShellResult) string {
	out := strings.TrimRight(res.Output, "\n")
	if res.Truncated {
		out += "\n…(output truncated)"
	}
	if res.ExitCode != 0 {
		return fmt.Sprintf("(exit %d)\n%s", res.ExitCode, out)
	}
	return out
}
