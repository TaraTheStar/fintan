// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
	"slices"
	"strings"
)

// A task is a prompt that runs later with nobody there, so making one,
// changing one and setting a stopped one going again each take a passkey
// touch that shows the prompt. Stopping and removing take a session: they
// take an instruction away, and stopping something that has gone wrong
// should never wait on a passkey.

type runJSON struct {
	Conversation string    `json:"conversation"`
	At           time.Time `json:"at"`
	Busy         bool      `json:"busy"`
	// Outcome is said, quiet, failed or stopped; empty while it runs.
	Outcome string `json:"outcome"`
	// Said is the start of what the run told its person, when it did.
	Said string `json:"said,omitempty"`
	// Name and Persona are given for a run whose task has been removed.
	Name    string `json:"name,omitempty"`
	Persona string `json:"persona,omitempty"`
}

// maxSaid is how much of a run's answer the list of runs carries.
const maxSaid = 200

// runOut describes one run for the list.
func (a *authn) runOut(c person.Conversation) runJSON {
	j := runJSON{Conversation: c.ID, At: c.CreatedAt, Busy: a.home.Busy(c.ID), Outcome: c.Outcome}
	if c.Outcome == person.RunSaid || (c.Outcome == "" && !j.Busy) {
		said, _ := a.home.Store.LastReply(c.ID)
		if r := []rune(strings.TrimSpace(said)); len(r) > maxSaid {
			j.Said = string(r[:maxSaid]) + "…"
		} else {
			j.Said = string(r)
		}
	}
	return j
}

type taskJSON struct {
	ID         int64     `json:"id"`
	Persona    string    `json:"persona"`
	Name       string    `json:"name"`
	Prompt     string    `json:"prompt"`
	Recurrence string    `json:"recurrence"`
	NextFire   time.Time `json:"nextFire"`
	Paused     bool      `json:"paused"`
	Failures   int       `json:"failures"`
	Once       bool      `json:"once"`
	// Kind, Spec and TZ are the schedule as stored, for the form that
	// changes it.
	Kind string    `json:"kind"`
	Spec string    `json:"spec"`
	TZ   string    `json:"tz"`
	Runs []runJSON `json:"runs"`
	codeJSON
}

// codeJSON is what a task runs in a container, as the page shows it and as
// the form that changes it sends it back.
type codeJSON struct {
	// Code is script, shell, or empty for a task that runs none.
	Code   string   `json:"code,omitempty"`
	Script string   `json:"script,omitempty"`
	Hosts  []string `json:"hosts,omitempty"`
	Keeps  bool     `json:"keeps,omitempty"`
	// Secrets names what each run is given, and Uses says of each what it
	// is. Missing names those the task has lost: it runs nothing until it
	// is changed.
	Secrets []string         `json:"secrets,omitempty"`
	Uses    []usedSecretJSON `json:"uses,omitempty"`
	Missing []string         `json:"missing,omitempty"`
}

func codeOut(c person.TaskCode) codeJSON {
	out := codeJSON{Code: c.Kind, Script: c.Script, Keeps: c.Keeps, Secrets: c.Secrets, Missing: c.Missing, Uses: secretsOut(c.Given)}
	for _, h := range c.Hosts {
		out.Hosts = append(out.Hosts, person.ShowHost(h))
	}
	return out
}

type proposalJSON struct {
	ID           int64     `json:"id"`
	Persona      string    `json:"persona"`
	Conversation string    `json:"conversation,omitempty"`
	Name         string    `json:"name"`
	Prompt       string    `json:"prompt"`
	Recurrence   string    `json:"recurrence"`
	ExpiresAt    time.Time `json:"expiresAt"`
	// Task is the task this would change, absent for a new one, and Changes
	// what would be different. Stale says that task has been changed since,
	// so that this can only be dismissed.
	Task    int64  `json:"task,omitempty"`
	Changes string `json:"changes,omitempty"`
	Stale   bool   `json:"stale,omitempty"`
	codeJSON
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request, a *authn) {
	all, err := a.home.Store.Tasks()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	convs, err := a.home.Store.Conversations()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tasks := make([]taskJSON, 0, len(all))
	live := map[int64]bool{}
	for _, t := range all {
		if !a.reaches(t.Persona) {
			continue
		}
		j := taskJSON{ID: t.ID, Persona: t.Persona, Name: t.Name, Prompt: t.Prompt, Recurrence: t.Recurrence(),
			NextFire: t.NextFire, Paused: t.Paused, Failures: t.Failures, Once: t.Kind == timing.KindOnce, Kind: t.Kind, Spec: t.Spec, TZ: t.TZ, Runs: []runJSON{},
			codeJSON: codeOut(t.Code)}
		for _, c := range convs {
			if c.Task == t.ID {
				j.Runs = append(j.Runs, a.runOut(c))
			}
		}
		slices.SortFunc(j.Runs, func(x, y runJSON) int { return y.At.Compare(x.At) })
		tasks = append(tasks, j)
		live[t.ID] = true
	}
	// A removed task leaves its runs behind as finished conversations. They
	// are listed here, or nothing would lead to them.
	removed := []runJSON{}
	for _, c := range convs {
		if c.Task != 0 && !live[c.Task] && a.reaches(c.Persona) {
			j := a.runOut(c)
			j.Name, j.Persona = c.Title, c.Persona
			removed = append(removed, j)
		}
	}
	slices.SortFunc(removed, func(x, y runJSON) int { return y.At.Compare(x.At) })
	waiting, err := a.home.Store.Proposals()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	proposals := make([]proposalJSON, 0, len(waiting))
	for _, p := range waiting {
		if !a.reaches(p.Persona) {
			continue
		}
		j := proposalJSON{ID: p.ID, Persona: p.Persona, Conversation: p.Conversation, Name: p.Name, Prompt: p.Prompt, ExpiresAt: p.ExpiresAt, Task: p.Task,
			codeJSON: codeOut(a.home.Store.Described(p.Code))}
		if a.device.Narrowed {
			// What a named secret is, its host and kind, is shown to a
			// device that could approve the task. One limited to some
			// personas is told the names its persona wrote and no more,
			// as it is told nothing of the secrets its person has.
			j.Uses = nil
		}
		if t, err := a.home.Store.PlanTask(p.Draft(), s.now()); err == nil {
			j.Recurrence = t.Recurrence()
			for _, old := range all {
				if old.ID == p.Task {
					j.Changes = person.SayChanges(old.Changes(t))
				}
			}
		}
		if p.Task != 0 {
			j.Stale = !slices.ContainsFunc(all, p.Fits)
		}
		proposals = append(proposals, j)
	}
	// code says whether this device may make a task that runs code, so the
	// page offers the choice only where an approval would be given.
	// The names a task could be handed, for the form, where the device
	// could make such a task.
	mayCode, names := a.home.Containers() && !a.device.Narrowed, []usedSecretJSON{}
	if mayCode {
		have, err := a.home.Store.Secrets()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		names = secretsOut(have)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks, "proposals": proposals, "removed": removed,
		"code": mayCode, "secrets": names})
}

// task returns one of the person's tasks if this device reaches its persona.
func (a *authn) task(id int64) (person.Task, error) {
	t, err := a.home.Store.Task(id)
	if err != nil {
		return person.Task{}, err
	}
	if !a.reaches(t.Persona) {
		return person.Task{}, errNotFound
	}
	return t, nil
}

func (s *Server) taskFromPath(w http.ResponseWriter, r *http.Request, a *authn) (person.Task, bool) {
	id, err := pathID(r, "id")
	if err == nil {
		var t person.Task
		if t, err = a.task(id); err == nil {
			return t, true
		}
	}
	s.fail(w, r, err)
	return person.Task{}, false
}

func (s *Server) handleTaskPause(w http.ResponseWriter, r *http.Request, a *authn) {
	t, ok := s.taskFromPath(w, r, a)
	if !ok {
		return
	}
	if err := a.home.Store.PauseTask(t.ID, true, t.NextFire); err != nil {
		s.fail(w, r, err)
		return
	}
	a.home.TasksChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTaskRun asks for one run now. The prompt is the one its person
// approved and the run is what the schedule would have done anyway, so it
// takes a session.
func (s *Server) handleTaskRun(w http.ResponseWriter, r *http.Request, a *authn) {
	t, ok := s.taskFromPath(w, r, a)
	if !ok {
		return
	}
	if t.Paused {
		// Otherwise a session alone could keep a stopped task running.
		s.fail(w, r, conflict("that task is stopped; set it going again first"))
		return
	}
	if err := a.home.RunTaskByHand(t); err != nil {
		if errors.Is(err, daemon.ErrRunByHand) {
			err = conflict(err.Error())
		}
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

func (s *Server) handleTaskRemove(w http.ResponseWriter, r *http.Request, a *authn) {
	t, ok := s.taskFromPath(w, r, a)
	if !ok {
		return
	}
	if _, err := a.home.Store.RemoveTask(t.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	// What its runs kept goes with it.
	if t.Code.Keeps {
		a.home.RemoveTaskFiles(t.ID)
	}
	a.home.TasksChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleProposalDismiss declines a proposal. Nothing is lost that was ever
// going to run.
func (s *Server) handleProposalDismiss(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := a.home.Store.Proposal(id)
	if err != nil || !a.reaches(p.Persona) {
		s.fail(w, r, errNotFound)
		return
	}
	if _, err := a.home.Store.DropProposal(id); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- the approvals ----

type taskParams struct {
	// ID names the task to change or set going. Proposal, when set, is a
	// proposal to approve as it stands, of a task or of a change to one; the
	// other fields are then ignored.
	ID       int64  `json:"id,omitempty"`
	Proposal int64  `json:"proposal,omitempty"`
	Persona  string `json:"persona,omitempty"`
	Name     string `json:"name,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Every    string `json:"every,omitempty"`
	Daily    string `json:"daily,omitempty"`
	Cron     string `json:"cron,omitempty"`
	At       string `json:"at,omitempty"`
	In       string `json:"in,omitempty"`
	TZ       string `json:"tz,omitempty"`
	// What the task runs in a container, if anything.
	Code    string   `json:"code,omitempty"`
	Script  string   `json:"script,omitempty"`
	Hosts   []string `json:"hosts,omitempty"`
	Keeps   bool     `json:"keeps,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
}

func (p taskParams) draft(persona string) person.TaskDraft {
	return person.TaskDraft{Persona: persona, Name: p.Name, Prompt: p.Prompt,
		When: timing.Spec{Every: p.Every, Daily: p.Daily, Cron: p.Cron, At: p.At, In: p.In, TZ: p.TZ},
		Code: person.TaskCode{Kind: p.Code, Script: p.Script, Hosts: p.Hosts, Keeps: p.Keeps, Secrets: p.Secrets}}
}

// mayRunCode refuses a task that runs code where its person cannot, and
// from a device that cannot widen what its person's containers do.
func mayRunCode(a *authn, t person.Task) error {
	if t.Code.Kind == "" {
		return nil
	}
	if !a.home.Containers() {
		return bad("this task runs code in a container, and the operator of this box has not let you run code")
	}
	if a.device.Narrowed {
		return errNarrowed
	}
	return nil
}

// plan resolves a request to make a task into the task it would be, and
// says who proposed it if a persona did. Summary and run both go through
// here, so the sentence shown and the row written come from the same place.
func (p taskParams) plan(s *Server, a *authn) (person.Task, bool, error) {
	draft, proposed := p.draft(p.Persona), false
	if p.Proposal != 0 {
		prop, err := a.home.Store.Proposal(p.Proposal)
		if err != nil || !a.reaches(prop.Persona) {
			return person.Task{}, false, errNotFound
		}
		if prop.Task != 0 {
			return person.Task{}, false, bad("that is a change to a task, not a new one")
		}
		draft, proposed = prop.Draft(), true
	}
	if !a.reaches(draft.Persona) {
		return person.Task{}, false, errNotFound
	}
	t, err := a.home.Store.PlanTask(draft, s.now())
	if err != nil {
		return person.Task{}, false, err
	}
	if err := mayRunCode(a, t); err != nil {
		return person.Task{}, false, err
	}
	return t, proposed, nil
}

// taskTerms is what every approval of a task says about how it will run.
// For a task that runs code it says which kind, in words, what the
// container reaches, and whether anything is left for the next run.
func taskTerms(t person.Task, persona string) string {
	kept := fmt.Sprintf("Its newest %d runs are kept and older ones are deleted.", person.MaxTaskRuns)
	if t.Code.Kind == "" {
		return "It runs with nobody there: it can read the web and its memory and add to its memory, and it tells you when it has something to say. " + kept
	}
	var b strings.Builder
	switch t.Code.Kind {
	case person.CodeScript:
		fmt.Fprintf(&b, "Each run first runs the script shown below, in a container, with nobody there. %q does not write or change what runs: it reads what the script printed and tells you. ", persona)
	case person.CodeShell:
		fmt.Fprintf(&b, "Each run gives %q a shell in a container, with nobody there: it writes and runs whatever it decides to, and what it reads during a run can steer what it runs in that run. ", persona)
	}
	if reaches := t.Code.Shown(); len(reaches) == 0 {
		b.WriteString("The container has no network. ")
	} else {
		fmt.Fprintf(&b, "The container reaches these and nothing else, and can send them anything in it: %s. ", strings.Join(reaches, ", "))
	}
	p := split(t.Code.Given)
	logins, keys, variables := p.logins, p.keys, p.variables
	if len(logins) > 0 {
		fmt.Fprintf(&b, "Each run is signed in as you at %s. %s ", signsIn(logins), loginMeans)
	}
	if len(keys) > 0 {
		fmt.Fprintf(&b, "Each run is signed in over SSH as %s. %s ", signsIn(keys), keyMeans)
	}
	if len(variables) > 0 {
		what := "this secret as a variable"
		if len(variables) > 1 {
			what = "these secrets as variables"
		}
		fmt.Fprintf(&b, "Each run is handed %s: %s. ", what, namesOf(variables))
		if t.Code.Kind == person.CodeShell {
			fmt.Fprintf(&b, "%q can read what it is handed, and something it reads during a run can have it send that to any host the container reaches. ", persona)
		} else if len(t.Code.Shown()) > 0 {
			b.WriteString("The script can send what it is handed to any host the container reaches. ")
		}
	}
	if n := len(t.Code.Given); n > 0 {
		each := "it"
		if n > 1 {
			each = "each"
		}
		fmt.Fprintf(&b, "The box keeps a copy of %s for this task, which it can read with nobody there, until the task is removed or changed to do without. ", each)
	}
	if t.Code.Keeps {
		b.WriteString("It has a directory of its own, which one run leaves for the next. ")
	} else {
		b.WriteString("Nothing a run writes is there for the next. ")
	}
	return b.String() + kept
}

// lacksNothing refuses to set going a task that has lost a secret it was
// to be handed. Its copy can only come back by an approval that names the
// secret, which changing the task is.
func lacksNothing(t person.Task) error {
	if len(t.Code.Missing) == 0 {
		return nil
	}
	return bad("this task was handed " + strings.Join(t.Code.Missing, ", ") + ", which has been removed since; change the task to say what it is handed now")
}

// taskDetail is the words an approval shows in full: the prompt, and under
// it the script, to the byte, when the task runs one.
func taskDetail(t person.Task) string {
	if t.Code.Kind != person.CodeScript {
		return t.Prompt
	}
	return t.Prompt + "\n\n──── the script ────\n" + t.Code.Script
}

func taskCreateSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	t, proposed, err := p.plan(s, a)
	if err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(t.Persona)
	if err != nil {
		return shown{}, err
	}
	sentence := fmt.Sprintf("Have %q do this by itself, %s, as the task %q. ", persona.Name, t.Recurrence(), t.Name)
	if proposed {
		sentence = fmt.Sprintf("%q proposed this. ", persona.Name) + sentence
	}
	return shown{Summary: sentence + taskTerms(t, persona.Name), Detail: taskDetail(t)}, nil
}

func taskCreateRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	t, _, err := p.plan(s, a)
	if err != nil {
		return nil, err
	}
	created, err := a.home.Store.CreateTask(t)
	if errors.Is(err, person.ErrLocked) {
		return nil, errLocked
	}
	if err != nil {
		return nil, err
	}
	if p.Proposal != 0 {
		_, _ = a.home.Store.DropProposal(p.Proposal)
	}
	a.home.TasksChanged()
	return map[string]any{"id": created.ID}, nil
}

// replan resolves a request to change a task into the task as it is and as
// it would be. A change a persona proposed is approved as it stands, and
// only while the task is still the one it was proposed for: otherwise it
// would undo what its person has changed since.
func (p taskParams) replan(s *Server, a *authn) (person.Task, person.Task, error) {
	id := p.ID
	var prop person.TaskProposal
	if p.Proposal != 0 {
		var err error
		if prop, err = a.home.Store.Proposal(p.Proposal); err != nil || prop.Task == 0 || !a.reaches(prop.Persona) {
			return person.Task{}, person.Task{}, errNotFound
		}
		id = prop.Task
	}
	old, err := a.task(id)
	if err != nil {
		return person.Task{}, person.Task{}, errNotFound
	}
	draft := p.draft(old.Persona)
	if p.Proposal != 0 {
		if !prop.Fits(old) {
			return person.Task{}, person.Task{}, conflict("the task has been changed since this was proposed; dismiss it, and ask for the change again if you still want it")
		}
		draft = prop.Draft()
	}
	t, err := a.home.Store.PlanTask(draft, s.now())
	if err != nil {
		return person.Task{}, person.Task{}, err
	}
	if err := mayRunCode(a, t); err != nil {
		return person.Task{}, person.Task{}, err
	}
	return old, t, nil
}

func taskEditSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	old, t, err := p.replan(s, a)
	if err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(t.Persona)
	if err != nil {
		return shown{}, err
	}
	sentence := ""
	if p.Proposal != 0 {
		sentence = fmt.Sprintf("%q proposed this. It changes %s. ", persona.Name, person.SayChanges(old.Changes(t)))
	}
	sentence += fmt.Sprintf("Change the task %q: have %q do this by itself, %s", old.Name, persona.Name, t.Recurrence())
	if t.Name != old.Name {
		sentence += fmt.Sprintf(", under the name %q", t.Name)
	}
	sentence += ". "
	if old.Paused {
		// Changing a task sets it going, and an approval says everything
		// it does.
		sentence += "It is stopped now, and this sets it going again. "
	}
	return shown{Summary: sentence + taskTerms(t, persona.Name), Detail: taskDetail(t)}, nil
}

func taskEditRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	old, t, err := p.replan(s, a)
	if err != nil {
		return nil, err
	}
	if err := a.home.Store.UpdateTask(old.ID, t); errors.Is(err, person.ErrLocked) {
		return nil, errLocked
	} else if err != nil {
		return nil, err
	}
	// A task that no longer has a directory of its own loses what was in
	// it: the approval just given said nothing is left for the next run.
	if old.Code.Keeps && !t.Code.Keeps {
		a.home.RemoveTaskFiles(old.ID)
	}
	if p.Proposal != 0 {
		_, _ = a.home.Store.DropProposal(p.Proposal)
	}
	a.home.TasksChanged()
	return map[string]any{"ok": true}, nil
}

// Setting a stopped task going again makes the box act on an instruction
// once more, so it takes the passkey even though the words have not changed.
func taskResumeSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	t, err := a.task(p.ID)
	if err != nil {
		return shown{}, errNotFound
	}
	if t.Kind == timing.KindOnce {
		return shown{}, bad("that task was to run once; change when it runs to set it going again")
	}
	if err := mayRunCode(a, t); err != nil {
		return shown{}, err
	}
	if err := lacksNothing(t); err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(t.Persona)
	if err != nil {
		return shown{}, err
	}
	return shown{
		Summary: fmt.Sprintf("Set the task %q going again: %q does this by itself, %s. ", t.Name, persona.Name, t.Recurrence()) + taskTerms(t, persona.Name),
		Detail:  taskDetail(t),
	}, nil
}

func taskResumeRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p taskParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	t, err := a.task(p.ID)
	if err != nil {
		return nil, errNotFound
	}
	if t.Kind == timing.KindOnce {
		return nil, bad("that task was to run once; change when it runs to set it going again")
	}
	if err := mayRunCode(a, t); err != nil {
		return nil, err
	}
	if err := lacksNothing(t); err != nil {
		return nil, err
	}
	next, err := daemon.NextRun(t, s.now())
	if err != nil {
		return nil, err
	}
	if err := a.home.Store.PauseTask(t.ID, false, next); err != nil {
		return nil, err
	}
	a.home.TasksChanged()
	return map[string]any{"ok": true}, nil
}
