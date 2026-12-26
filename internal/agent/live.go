// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// Binding is what a persona gives a conversation opened under it: the system
// prompt built from its character, the memory it may touch, and the reminder
// seam bound to it.
type Binding struct {
	System    string
	Banks     *bank.Set
	Reminders tools.Reminders
	Tasks     tools.Tasks
	// Forgetting files what a persona asks to have forgotten.
	Forgetting tools.Forgetting
	// Calendar is the calendar of the persona's person. It is the same one
	// under every persona of theirs.
	Calendar tools.Calendar
	// Shell gives a conversation its container. nil means its person has
	// none, and the conversation is then offered no shell either.
	Shell func(conversation string) tools.ShellRunner
	// Registry replaces the tools a conversation is offered. nil leaves
	// Live's own. It is how a person with containers is offered the shell
	// and everybody else is not.
	Registry *tools.Registry
}

// Run is what makes a conversation a run of a task rather than a chat: fewer
// tools, a note to the persona that nobody is there, and a way to say there
// is nothing to report.
type Run struct {
	// Registry replaces the conversation's tools. A run can do less than a
	// chat: nothing that runs unattended arranges anything further.
	Registry *tools.Registry
	// Note is added to the end of the system prompt.
	Note string
	// Quiet is what the nothing-to-report tool calls.
	Quiet func()
	// ReadsCalendar leaves the conversation its person's calendar to read.
	// It never leaves it one to change.
	ReadsCalendar bool
	// Shell is the run's container, for a task whose approval gave its
	// persona a shell. nil for every other run.
	Shell tools.ShellRunner
	// Situation, when set, replaces what the persona is told each turn
	// about its tools and memory, for a conversation that has neither.
	Situation *Situation
}

// Runner reports whether a conversation is a run of a task, and if so what
// that changes. nil for an ordinary conversation.
type Runner func(conversation string) (*Run, error)

// ModelChoice is the model a conversation is answered by: the client that
// reaches it, its window and when that is condensed, and what the page calls
// it.
type ModelChoice struct {
	Client        llm.ChatClient
	ContextWindow int
	CompactAt     int
	Label         string
	// Vision says it can see pictures.
	Vision bool
}

// Chooser resolves a conversation to its model. nil ⇒ every conversation
// uses the template's client and window.
type Chooser func(conversation string) (ModelChoice, error)

// Binder resolves a persona to its Binding. Live holds one rather than
// a person's store, because which memory a persona binds is the store's
// answer and Live only needs the answer.
//
// A nil Binder is the default-deny state: every conversation gets the conduct
// prompt alone and no memory, so the memory tools report having none rather
// than reaching a bank nothing bound.
type Binder func(persona string) (Binding, error)

// Live holds one person's live conversations, each its own Agent against
// the shared client, registry, store and bus. Submit routes a message to the
// named conversation, building its Agent and loading its stored history the
// first time it is addressed.
//
// There is one Live per person. Its store is that person's and its bus is
// that person's, so nothing one person's conversation says or publishes has a
// path to another's.
//
// Each Agent serialises its own turns, so two messages to one conversation
// queue. Which conversations may run at the same time across the box is not
// decided here: the model client they share admits one call at a time.
type Live struct {
	// opts is the template every Agent is built from. Its Conversation,
	// Persona, System and ToolCtx are replaced per conversation.
	opts   Options
	bind   Binder
	run    Runner
	choose Chooser

	mu   sync.Mutex
	live map[string]*Agent
	// working counts what is being done in each conversation's Agent right
	// now, and stale names those to be dropped when it is done. See Forget.
	working map[string]int
	stale   map[string]bool
}

// LiveOptions configures NewLive.
type LiveOptions struct {
	Options
	// Bind resolves a persona to what its conversations get. nil ⇒ no memory
	// and the conduct prompt alone.
	Bind Binder
	// Run says which conversations are runs of a task. nil ⇒ none are.
	Run Runner
	// Model says which model answers a conversation. nil ⇒ the one in
	// Options.
	Model Chooser
}

// NewLive builds an empty Live. Conversations are opened on demand.
func NewLive(opts LiveOptions) *Live {
	return &Live{opts: opts.Options, bind: opts.Bind, run: opts.Run, choose: opts.Model, live: map[string]*Agent{},
		working: map[string]int{}, stale: map[string]bool{}}
}

// Open returns the live Agent for a conversation, building it on first use
// and loading its stored history then. Concurrent Opens of the same id return
// the same Agent.
//
// This is where a conversation acquires its persona, and the only place. The
// persona is read from the conversation's own row, never taken from the
// caller: a conversation names its persona when it is created and keeps it,
// so there is no argument here by which a message could be answered under a
// different one, or memory read under one persona written into another.
//
// A finished conversation is refused. It is read-only, and an Agent for it
// would only exist to add to it.
func (c *Live) Open(conversation string) (*Agent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.opts
	if o.Store == nil {
		return nil, fmt.Errorf("there is no store to open conversation %q from", conversation)
	}
	persona, ended, err := o.Store.ConversationPersona(conversation)
	if err != nil {
		return nil, err
	}
	if ended {
		delete(c.live, conversation)
		return nil, person.ErrEnded
	}
	if a, ok := c.live[conversation]; ok {
		return a, nil
	}
	o.Conversation, o.Persona = conversation, persona
	// The model is settled before anything is sized by its window.
	if c.choose != nil {
		m, err := c.choose(conversation)
		if err != nil {
			return nil, fmt.Errorf("choose a model for conversation %q: %w", conversation, err)
		}
		o.Client, o.ContextWindow, o.CompactAt, o.ModelLabel, o.Vision = m.Client, m.ContextWindow, m.CompactAt, m.Label, m.Vision
	}

	// The copy of the tool context is unconditional on purpose. Stamping the
	// shared template instead would give every conversation the last-opened
	// one's provenance and, worse, its banks.
	var b Binding
	if c.bind != nil {
		if b, err = c.bind(persona); err != nil {
			return nil, fmt.Errorf("bind conversation %q to persona %q: %w", conversation, persona, err)
		}
	}
	tc := o.ToolCtx.WithBanks(b.Banks)
	tc.Reminders, tc.Tasks, tc.Calendar, tc.Forgetting = b.Reminders, b.Tasks, b.Calendar, b.Forgetting
	tc.Persona, tc.Conversation = persona, conversation
	if b.Shell != nil {
		tc.Shell = b.Shell(conversation)
	}
	if b.Registry != nil {
		o.Registry = b.Registry
	}
	tc.ResultBudget = ResultBudget(o.ContextWindow, Budget(o.ContextWindow, o.MaxTokens, o.CompactAt))
	// Provenance: every record this conversation remembers says so.
	tc.Origin = person.Origin(conversation)
	o.ToolCtx = tc
	o.System = b.System
	if c.run != nil {
		run, err := c.run(conversation)
		if err != nil {
			return nil, fmt.Errorf("open conversation %q as a run: %w", conversation, err)
		}
		if run != nil {
			// The seams a run must not have are taken away here as well as
			// left out of its registry, so a tool that reached the registry
			// by mistake would still find nothing to arrange with.
			tc.Reminders, tc.Tasks, tc.Calendar, tc.Forgetting, tc.Quiet = nil, nil, nil, nil, run.Quiet
			// A run never has the conversation's shell. One whose task was
			// approved with a shell has the run's own.
			tc.Shell = run.Shell
			if run.ReadsCalendar {
				tc.Calendar = tools.ReadOnly(b.Calendar)
			}
			o.Registry = run.Registry
			if run.Situation != nil {
				o.Situation = run.Situation
			}
			o.System = strings.TrimSpace(o.System + "\n\n" + run.Note)
		}
	}

	a, err := New(o)
	if err != nil {
		return nil, err
	}
	c.live[conversation] = a
	return a, nil
}

// Forget drops the live Agent for a conversation, so the next message builds
// a fresh one from the store. It is called when a conversation is ended or
// deleted, and when what its Agent was built from has changed.
//
// An Agent in the middle of a turn is dropped when the turn is over, not
// before. Dropped at once, the next thing to open the conversation, a page
// asking how full it is, would build another from the store while the turn
// was still writing to it, and that one would answer the next message
// without ever having seen the end of this one.
func (c *Live) Forget(conversation string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetLocked(conversation)
}

func (c *Live) forgetLocked(conversation string) {
	if c.working[conversation] > 0 {
		c.stale[conversation] = true
		return
	}
	delete(c.live, conversation)
}

// work marks a conversation's Agent as in use until the func it returns is
// called, which then drops the Agent if it was forgotten meanwhile.
func (c *Live) work(conversation string) (done func()) {
	c.mu.Lock()
	c.working[conversation]++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.working[conversation]--; c.working[conversation] > 0 {
			return
		}
		delete(c.working, conversation)
		if c.stale[conversation] {
			delete(c.stale, conversation)
			delete(c.live, conversation)
		}
	}
}

// ForgetAll drops every live Agent. Each holds its conversation in memory,
// in the clear, so they go when their person's key does.
func (c *Live) ForgetAll() { c.ForgetAllBut(nil) }

// ForgetAllBut drops every live Agent except those of the conversations
// named, which are still being worked on.
func (c *Live) ForgetAllBut(keep []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	live := map[string]*Agent{}
	for _, id := range keep {
		if a, ok := c.live[id]; ok {
			live[id] = a
		}
	}
	c.live = live
}

// ForgetPersona drops every live Agent opened under a persona. It is called
// when the persona's character is edited: an Agent holds the system prompt it
// was built with, and the next message should be answered in the character
// its person just approved, not the one before it.
func (c *Live) ForgetPersona(persona string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, a := range c.live {
		if a.persona == persona {
			c.forgetLocked(id)
		}
	}
}

// LiveIDs reports which conversations have an Agent right now. A fresh map
// each call, so the caller cannot race the live one.
func (c *Live) LiveIDs() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make(map[string]bool, len(c.live))
	for id := range c.live {
		ids[id] = true
	}
	return ids
}

// Compact runs a compaction on one conversation on demand.
//
// It goes through Live rather than the store because a live Agent
// holds its history in memory: compacting on disk alone would leave that
// Agent replaying the transcript its person just asked to have bounded.
func (c *Live) Compact(ctx context.Context, conversation, keep string) (Result, error) {
	defer c.work(conversation)()
	a, err := c.Open(conversation)
	if err != nil {
		return Result{}, err
	}
	return a.Compact(ctx, keep)
}

// Meter reports how full one conversation's context is, opening it if it
// was not already.
func (c *Live) Meter(conversation string) (Meter, error) {
	a, err := c.Open(conversation)
	if err != nil {
		return Meter{}, err
	}
	return a.Meter(), nil
}

// Takes reports why pictures cannot be sent in a conversation, or nil.
func (c *Live) Takes(conversation string, pics []picture.Picture) error {
	a, err := c.Open(conversation)
	if err != nil {
		return err
	}
	return a.takes(pics)
}

// Clear cuts one conversation's context off from what was said so far,
// through Live for the reason Compact is.
func (c *Live) Clear(ctx context.Context, conversation string) (Result, error) {
	defer c.work(conversation)()
	a, err := c.Open(conversation)
	if err != nil {
		return Result{}, err
	}
	return a.Clear(ctx)
}

// Submit routes a message to a conversation. It blocks until the turn is
// quiescent; the daemon calls it from a goroutine and the reply reaches the
// page over the bus, tagged with the conversation.
func (c *Live) Submit(ctx context.Context, conversation, text string, pics ...person.NewPicture) error {
	defer c.work(conversation)()
	a, err := c.Open(conversation)
	if err != nil {
		// The submit was acknowledged before this ran, and no Agent exists to
		// speak for a conversation that could not be opened — so say it here,
		// or the page waits on a turn that never started.
		if b := c.opts.Bus; b != nil {
			b.PublishFor(conversation, bus.KindError, map[string]any{"message": err.Error()})
			b.PublishFor(conversation, bus.KindTurnDone, map[string]any{})
		}
		return err
	}
	return a.Submit(ctx, text, pics...)
}
