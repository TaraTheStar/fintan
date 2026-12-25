// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/timing"
)

// CodeNone, in a TaskChange, has a task run no code any more.
const CodeNone = "none"

// TaskChange is what a persona asks to have different about a task. What is
// nil or empty stays as it is.
type TaskChange struct {
	Name   string
	Prompt string
	// When is a new schedule. A wall-clock one that names no zone keeps the
	// task's, and a zone alone moves the schedule the task has.
	When timing.Spec
	// Runs is CodeScript, CodeShell or CodeNone.
	Runs   string
	Script string
	Hosts  *[]string
	Keeps  *bool
}

// ProposeChange files a proposal to change one of a persona's own tasks. It
// changes nothing: like a new task, it waits for its person's passkey.
//
// A task that holds secrets may have only its name, schedule and prompt
// changed this way, and one with a shell not its prompt either, since there
// the prompt decides what is run with them. Its person agreed to hand those
// secrets to that code and those hosts, and only they put others in place.
//
// One change waits for a task at a time: a newer one replaces it.
func (s *Store) ProposeChange(persona string, id int64, c TaskChange, conversation string, now time.Time) (TaskProposal, []string, error) {
	old, err := s.Task(id)
	if errors.Is(err, ErrNotFound) || (err == nil && old.Persona != persona) {
		return TaskProposal{}, nil, refuse("you have no task #%d", id)
	}
	if err != nil {
		return TaskProposal{}, nil, err
	}
	if len(old.Code.Missing) > 0 {
		return TaskProposal{}, nil, refuse("this task has lost a secret it was handed, so your person has to change it themselves, on the Tasks page")
	}
	d := c.over(old)
	t, err := s.PlanTask(d, now)
	if err != nil {
		return TaskProposal{}, nil, err
	}
	if t.Kind == timing.KindOnce && !t.NextFire.After(now) {
		return TaskProposal{}, nil, refuse("that time has passed; say when the task is to run")
	}
	changes := old.Changes(t)
	if len(changes) == 0 {
		return TaskProposal{}, nil, refuse("that is what the task is already, so there is nothing to change")
	}
	if len(old.Code.Secrets) > 0 {
		for _, what := range changes {
			switch what {
			case ChangedName, ChangedSchedule:
				continue
			case ChangedPrompt:
				if old.Code.Kind != CodeShell {
					continue
				}
			}
			return TaskProposal{}, nil, refuse("this task is handed secrets, so only your person can change %s, on the Tasks page", what)
		}
	}
	p, err := s.fileProposal(t, d.When, old.ID, old.basis(), conversation, now)
	return p, changes, err
}

// over lays a change on the task it is to.
func (c TaskChange) over(old Task) TaskDraft {
	d := TaskDraft{Persona: old.Persona, Name: old.Name, Prompt: old.Prompt, When: old.when(),
		Code: TaskCode{Kind: old.Code.Kind, Script: old.Code.Script, Hosts: old.Code.Hosts, Keeps: old.Code.Keeps, Secrets: old.Code.Secrets}}
	if strings.TrimSpace(c.Name) != "" {
		d.Name = c.Name
	}
	if strings.TrimSpace(c.Prompt) != "" {
		d.Prompt = c.Prompt
	}
	if form := c.When; form != (timing.Spec{TZ: form.TZ}) {
		d.When = form
		if form.TZ == "" && form.Every == "" && form.In == "" {
			d.When.TZ = old.TZ
		}
	} else if form.TZ != "" {
		d.When.TZ = form.TZ
	}
	if c.Runs == CodeNone {
		// Secrets stay named, so that the task is refused rather than
		// quietly losing them.
		d.Code = TaskCode{Secrets: old.Code.Secrets}
	} else if c.Runs != "" && c.Runs != d.Code.Kind {
		d.Code.Kind, d.Code.Script = c.Runs, ""
	}
	if strings.TrimSpace(c.Script) != "" {
		d.Code.Script = c.Script
	}
	if c.Hosts != nil {
		d.Code.Hosts = *c.Hosts
	}
	if c.Keeps != nil {
		d.Code.Keeps = *c.Keeps
	}
	return d
}

// when is a task's schedule as it would be asked for.
func (t Task) when() timing.Spec {
	switch t.Kind {
	case timing.KindEvery:
		return timing.Spec{Every: t.Spec}
	case timing.KindDaily:
		return timing.Spec{Daily: t.Spec, TZ: t.TZ}
	case timing.KindCron:
		return timing.Spec{Cron: t.Spec, TZ: t.TZ}
	default:
		return timing.Spec{At: t.NextFire.UTC().Format(time.RFC3339), TZ: t.TZ}
	}
}

// What can differ between a task and a change to it, as an approval says it.
const (
	ChangedName     = "the name"
	ChangedPrompt   = "the prompt"
	ChangedSchedule = "when it runs"
	ChangedKind     = "what kind of code it runs"
	ChangedScript   = "the script"
	ChangedHosts    = "the hosts it reaches"
	ChangedKeeps    = "whether it keeps files between runs"
	ChangedSecrets  = "the secrets it is handed"
)

// SayChanges is a list of changes as a sentence has it.
func SayChanges(list []string) string {
	if len(list) < 2 {
		return strings.Join(list, "")
	}
	last := len(list) - 1
	return strings.Join(list[:last], ", ") + " and " + list[last]
}

// Changes says what is different about a task as next would have it.
func (t Task) Changes(next Task) []string {
	var out []string
	add := func(differs bool, what string) {
		if differs {
			out = append(out, what)
		}
	}
	add(t.Name != next.Name, ChangedName)
	add(t.Prompt != next.Prompt, ChangedPrompt)
	add(t.Kind != next.Kind || t.Spec != next.Spec || t.TZ != next.TZ ||
		(t.Kind == timing.KindOnce && t.NextFire.Unix() != next.NextFire.Unix()), ChangedSchedule)
	add(t.Code.Kind != next.Code.Kind, ChangedKind)
	add(t.Code.Script != next.Code.Script, ChangedScript)
	add(!slices.Equal(t.Code.Hosts, next.Code.Hosts), ChangedHosts)
	add(t.Code.Keeps != next.Code.Keeps, ChangedKeeps)
	add(!slices.Equal(slices.Sorted(slices.Values(t.Code.Secrets)), slices.Sorted(slices.Values(next.Code.Secrets))), ChangedSecrets)
	return out
}

// basis is a digest of everything about a task that its person approved.
// When it was made is part of it, since a removed task's id can be used
// again.
func (t Task) basis() string {
	at := ""
	if t.Kind == timing.KindOnce {
		at = t.NextFire.UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal([]any{t.Persona, t.CreatedAt.UTC().Format(time.RFC3339), t.Name, t.Prompt, t.Kind, t.Spec, t.TZ, at,
		t.Code.Kind, t.Code.Script, t.Code.hostLines(), t.Code.Keeps, t.Code.Given, t.Code.Missing})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Fits says whether a proposed change is still to the task as it now is.
func (p TaskProposal) Fits(t Task) bool {
	return p.Task != 0 && p.Task == t.ID && p.Persona == t.Persona && p.basis == t.basis()
}
