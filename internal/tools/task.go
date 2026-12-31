// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// Tasks is the whole of what a conversation can do about tasks: read its
// persona's own, and suggest one or a change to one.
//
// There is no method here that makes a task, changes one or stops one. A
// task is a prompt that runs later, so it is what its person has read and
// approved with their passkey; what a persona holds is a way to put one in
// front of them. Stopping one is the page's too, or something a persona read
// could talk it into silencing a task that keeps watch.
type Tasks interface {
	List() ([]person.Task, error)
	ProposeChange(task int64, c person.TaskChange, conversation string, now time.Time) (person.TaskProposal, []string, error)
	Propose(d person.TaskDraft, conversation string, now time.Time) (person.TaskProposal, error)
}

// ProposeTaskToolName is the tool's name, shared with the prompt.
const ProposeTaskToolName = "propose_task"

// ProposeTaskTool puts a task in front of a persona's person for approval.
//
// It arranges nothing. A reminder may be set outright because it carries
// words and no prompt; this carries a prompt, so it stops at a proposal.
type ProposeTaskTool struct {
	// Code offers the tasks that run code in a container. It is set only
	// where the conversation's person may run code; everybody else is
	// offered the task they always were, and told of no other.
	Code bool
}

func (ProposeTaskTool) Name() string { return ProposeTaskToolName }

// codeTasks is what the tool says about tasks that run code.
const codeTasks = " A task can also run code in a container made for each run, with nobody there. `runs: \"script\"` runs one script " +
	"that your person reads and approves as text: you then only read what it printed, which is the safer kind and the one to propose " +
	"whenever the job is the same each time. `runs: \"shell\"` gives you a shell in the run to write what you need. Either way the " +
	"container reaches only the `hosts` named here, which cannot be added to later, and keeps nothing from one run to the next unless " +
	"`keeps` is true."

func (t ProposeTaskTool) Description() string {
	if t.Code {
		return ProposeTaskTool{}.Description() + codeTasks
	}
	return "Propose a task: something for you to do by yourself on a schedule, such as checking a page every morning and telling your person what changed. " +
		"This only proposes. Nothing runs until your person reads the proposal in fintan's Tasks page and approves it with their passkey, so tell them it is waiting there. " +
		"For words to be delivered later with nothing done, use `remind` instead. " +
		"To change a task there is, read it with `" + ReadTasksToolName + "` and give its number as `task` with only what is to be different: do not propose a second one. " +
		"The task goes on as it is until the change is approved. You cannot stop or remove a task; your person does that on the Tasks page."
}

func (t ProposeTaskTool) Parameters() map[string]any {
	params := ProposeTaskTool{}.baseParameters()
	if t.Code {
		props := params["properties"].(map[string]any)
		props["runs"] = map[string]any{"type": "string", "enum": []string{person.CodeScript, person.CodeShell, person.CodeNone}, "description": "Leave out for a task that runs no code. In a change, leave out to keep what it runs, or \"none\" to have it run no code"}
		props["script"] = map[string]any{"type": "string", "description": "For runs: \"script\". The whole script, starting with a #! line or run with sh. Your person approves exactly this text"}
		props["hosts"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "Every host the run's container needs, each named exactly: pypi.org. HTTPS on port 443 unless written host:port. None means no network"}
		props["keeps"] = map[string]any{"type": "boolean", "description": "Give the task a directory of its own, /keep, that one run leaves for the next"}
	}
	return params
}

func (ProposeTaskTool) baseParameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{"type": "integer", "description": "To change a task there is: its number, from `" + ReadTasksToolName + "`. Everything else you leave out stays as it is"},
			"name": map[string]any{"type": "string", "description": "A short name for the task. A new task needs one"},
			"prompt": map[string]any{
				"type": "string",
				"description": "What you are to do each time. A new task needs one, and in a change this replaces the whole of it. Written as the instruction you will be given. " +
					"You will run it with nobody to ask, so it must stand on its own: say what to look at and what is worth reporting",
			},
			"daily": map[string]any{"type": "string", "description": "Run every day at a wall-clock time: \"07:30\""},
			"every": map[string]any{"type": "string", "description": "Run on an interval of at least 15 minutes: \"6h\", \"1d\""},
			"cron":  map[string]any{"type": "string", "description": "Run on a cron expression: \"0 9 * * mon-fri\""},
			"at":    map[string]any{"type": "string", "description": "Run once at a moment: \"2026-08-04T09:00\""},
			"in":    map[string]any{"type": "string", "description": "Run once after a delay: \"2h\", \"3d\""},
			"tz":    map[string]any{"type": "string", "description": "IANA zone for `daily`, `cron` or `at`, such as \"America/Toronto\""},
		},
	}
}

// code reads what the proposed task is to run. Where the tool does not
// offer code, whatever a model sent is dropped and the task runs none.
func (t ProposeTaskTool) code(args map[string]any) person.TaskCode {
	if !t.Code {
		return person.TaskCode{}
	}
	c := person.TaskCode{Kind: strings.TrimSpace(str(args, "runs")), Script: str(args, "script")}
	if c.Kind == person.CodeNone {
		c.Kind = ""
	}
	c.Keeps, _ = args["keeps"].(bool)
	c.Hosts, _ = hostsArg(args)
	return c
}

// hostsArg reads the hosts a call names, and whether it named any list at
// all: an empty one takes a task's hosts away.
func hostsArg(args map[string]any) ([]string, bool) {
	raw, ok := args["hosts"].([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, h := range raw {
		if s, ok := h.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out, true
}

func whenArg(args map[string]any) timing.Spec {
	return timing.Spec{
		In:    strings.TrimSpace(str(args, "in")),
		At:    strings.TrimSpace(str(args, "at")),
		Daily: strings.TrimSpace(str(args, "daily")),
		Every: strings.TrimSpace(str(args, "every")),
		Cron:  strings.TrimSpace(str(args, "cron")),
		TZ:    strings.TrimSpace(str(args, "tz")),
	}
}

// change proposes that a task there is be different.
func (t ProposeTaskTool) change(task int64, args map[string]any, tc *Context) (Result, error) {
	c := person.TaskChange{Name: oneLine(str(args, "name")), Prompt: str(args, "prompt"), When: whenArg(args)}
	if t.Code {
		c.Runs, c.Script = strings.TrimSpace(str(args, "runs")), str(args, "script")
		if hosts, ok := hostsArg(args); ok {
			c.Hosts = &hosts
		}
		if keeps, ok := args["keeps"].(bool); ok {
			c.Keeps = &keeps
		}
	}
	p, changes, err := tc.Tasks.ProposeChange(task, c, tc.Conversation, tc.Now())
	if err != nil {
		return Result{}, err
	}
	return Result{LLMOutput: fmt.Sprintf(
		"Proposed a change to task #%d: %s. Everything else about it stays. The task goes on as it was until your person approves this on the Tasks page with their passkey, within %d days. "+
			"It replaces any change to this task that was already waiting, so propose again with everything that is to differ if there is more.",
		p.Task, person.SayChanges(changes), int(person.ProposalTTL.Hours()/24))}, nil
}

func (t ProposeTaskTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Tasks == nil {
		return Result{LLMOutput: "Tasks cannot be proposed from here; nothing was proposed."}, nil
	}
	// Some models fill in every field, a number they have none for with
	// nothing or 0. No task is numbered 0.
	if v := args["task"]; v != nil && v != "" {
		id, ok := intArg(args, "task")
		if !ok {
			return Result{}, fmt.Errorf("`task` is a task's number, from `%s`", ReadTasksToolName)
		}
		if id != 0 {
			return t.change(id, args, tc)
		}
	}
	p, err := tc.Tasks.Propose(person.TaskDraft{
		Persona: tc.Persona,
		Name:    oneLine(str(args, "name")),
		Prompt:  str(args, "prompt"),
		When:    whenArg(args),
		Code:    t.code(args),
	}, tc.Conversation, tc.Now())
	if err != nil {
		return Result{}, err
	}
	return Result{LLMOutput: fmt.Sprintf(
		"Proposed (#%d). It does nothing yet: your person has to approve it on the Tasks page with their passkey, within %d days.",
		p.ID, int(person.ProposalTTL.Hours()/24))}, nil
}

// ReadTasksToolName is the tool's name, shared with the prompt.
const ReadTasksToolName = "read_tasks"

// ReadTasksTool shows a persona the tasks it runs, so that it can propose a
// change to one from what it says now. It names the secrets a task is
// handed and has no way to their values.
type ReadTasksTool struct{}

func (ReadTasksTool) Name() string { return ReadTasksToolName }

func (ReadTasksTool) Description() string {
	return "Read the tasks you run by yourself. With no `id`, lists them all, stopped ones too, by number, name and schedule. " +
		"With one, shows everything about that task: its whole prompt, and its script and hosts if it runs code. " +
		"Read a task before you propose a change to it."
}

func (ReadTasksTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id": map[string]any{"type": "integer", "description": "The task to show in full. Leave out to list them"},
		},
	}
}

func (ReadTasksTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Tasks == nil {
		return Result{LLMOutput: "Tasks cannot be read from here."}, nil
	}
	tasks, err := tc.Tasks.List()
	if err != nil {
		return Result{}, err
	}
	if id, _ := intArg(args, "id"); id != 0 {
		for _, t := range tasks {
			if t.ID == id {
				return Result{LLMOutput: wholeTask(t)}, nil
			}
		}
		return Result{LLMOutput: fmt.Sprintf("You have no task #%d.", id)}, nil
	}
	if len(tasks) == 0 {
		return Result{LLMOutput: "You have no tasks."}, nil
	}
	lines := make([]string, 0, len(tasks))
	for _, t := range tasks {
		lines = append(lines, taskLine(t))
	}
	return Result{LLMOutput: strings.Join(lines, "\n")}, nil
}

func taskLine(t person.Task) string {
	line := fmt.Sprintf("#%d %q, %s", t.ID, t.Name, t.Recurrence())
	switch {
	case t.Paused && t.Kind == timing.KindOnce:
		line += ", not going to run again"
	case t.Paused:
		line += ", stopped"
	}
	return line
}

func wholeTask(t person.Task) string {
	var b strings.Builder
	b.WriteString(taskLine(t) + "\n")
	if t.Code.Kind != "" {
		fmt.Fprintf(&b, "Runs: %s\n", t.Code.Kind)
		hosts := "none"
		if shown := t.Code.Shown(); len(shown) > 0 {
			hosts = strings.Join(shown, ", ")
		}
		fmt.Fprintf(&b, "Hosts: %s\nKeeps files between runs: %t\n", hosts, t.Code.Keeps)
		if len(t.Code.Secrets) > 0 {
			fmt.Fprintf(&b, "Handed secrets, so only your person can change its code, hosts or files%s: %s\n",
				map[bool]string{true: ", or its prompt"}[t.Code.Kind == person.CodeShell], strings.Join(t.Code.Secrets, ", "))
		}
	}
	fmt.Fprintf(&b, "\nPrompt:\n%s\n", t.Prompt)
	if t.Code.Kind == person.CodeScript {
		fmt.Fprintf(&b, "\nScript:\n%s", t.Code.Script)
	}
	return b.String()
}

// NothingToReportToolName is the tool's name, shared with the prompt.
const NothingToReportToolName = "nothing_to_report"

// NothingToReportTool is how a run of a task says its person need not be
// told. Without it a task that watches for a change would be a notice every
// day saying nothing changed.
type NothingToReportTool struct{}

func (NothingToReportTool) Name() string { return NothingToReportToolName }

func (NothingToReportTool) Description() string {
	return "Say that this run of the task found nothing your person needs to be told, so they are not notified. " +
		"Call it only when that is true, and then call it even if the instruction asks for a line saying all is well. The run is still kept, and what you write as your answer is still there for them to read."
}

func (NothingToReportTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (NothingToReportTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Quiet == nil {
		return Result{LLMOutput: "This is not a run of a task, so there is nothing to stay quiet about."}, nil
	}
	tc.Quiet()
	return Result{LLMOutput: "Noted: your person will not be notified about this run."}, nil
}
