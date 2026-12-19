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

// Tasks is the whole of what a conversation can do about tasks: suggest one.
//
// There is no method here that makes a task, changes one or lists one. A task
// is a prompt that runs later, so it exists only when its person has read it
// and approved it with their passkey; what a persona holds is a way to put
// one in front of them.
type Tasks interface {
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
		"For words to be delivered later with nothing done, use `remind` instead."
}

func (t ProposeTaskTool) Parameters() map[string]any {
	params := ProposeTaskTool{}.baseParameters()
	if t.Code {
		props := params["properties"].(map[string]any)
		props["runs"] = map[string]any{"type": "string", "enum": []string{"script", "shell"}, "description": "Leave out for a task that runs no code"}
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
			"name": map[string]any{"type": "string", "description": "A short name for the task"},
			"prompt": map[string]any{
				"type": "string",
				"description": "What you are to do each time, written as the instruction you will be given. " +
					"You will run it with nobody to ask, so it must stand on its own: say what to look at and what is worth reporting",
			},
			"daily": map[string]any{"type": "string", "description": "Run every day at a wall-clock time: \"07:30\""},
			"every": map[string]any{"type": "string", "description": "Run on an interval of at least 15 minutes: \"6h\", \"1d\""},
			"cron":  map[string]any{"type": "string", "description": "Run on a cron expression: \"0 9 * * mon-fri\""},
			"at":    map[string]any{"type": "string", "description": "Run once at a moment: \"2026-08-04T09:00\""},
			"in":    map[string]any{"type": "string", "description": "Run once after a delay: \"2h\", \"3d\""},
			"tz":    map[string]any{"type": "string", "description": "IANA zone for `daily`, `cron` or `at`, such as \"America/Toronto\""},
		},
		"required": []string{"name", "prompt"},
	}
}

// code reads what the proposed task is to run. Where the tool does not
// offer code, whatever a model sent is dropped and the task runs none.
func (t ProposeTaskTool) code(args map[string]any) person.TaskCode {
	if !t.Code {
		return person.TaskCode{}
	}
	c := person.TaskCode{Kind: strings.TrimSpace(str(args, "runs")), Script: str(args, "script")}
	c.Keeps, _ = args["keeps"].(bool)
	if raw, ok := args["hosts"].([]any); ok {
		for _, h := range raw {
			if s, ok := h.(string); ok && strings.TrimSpace(s) != "" {
				c.Hosts = append(c.Hosts, s)
			}
		}
	}
	return c
}

func (t ProposeTaskTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Tasks == nil {
		return Result{LLMOutput: "Tasks cannot be proposed from here; nothing was proposed."}, nil
	}
	p, err := tc.Tasks.Propose(person.TaskDraft{
		Persona: tc.Persona,
		Name:    oneLine(str(args, "name")),
		Prompt:  str(args, "prompt"),
		When: timing.Spec{
			In:    strings.TrimSpace(str(args, "in")),
			At:    strings.TrimSpace(str(args, "at")),
			Daily: strings.TrimSpace(str(args, "daily")),
			Every: strings.TrimSpace(str(args, "every")),
			Cron:  strings.TrimSpace(str(args, "cron")),
			TZ:    strings.TrimSpace(str(args, "tz")),
		},
		Code: t.code(args),
	}, tc.Conversation, tc.Now())
	if err != nil {
		return Result{}, err
	}
	return Result{LLMOutput: fmt.Sprintf(
		"Proposed (#%d). It does nothing yet: your person has to approve it on the Tasks page with their passkey, within %d days.",
		p.ID, int(person.ProposalTTL.Hours()/24))}, nil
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
		"Call it only when that is true. The run is still kept, and what you write as your answer is still there for them to read."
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
