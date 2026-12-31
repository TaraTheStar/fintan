// SPDX-License-Identifier: AGPL-3.0-or-later

// Package tools defines the tool seam and registry. Tools are what a persona
// may do; the registry is what a conversation is offered.
package tools

import (
	"fmt"
	"net/http"
	"time"

	aztools "github.com/TaraTheStar/azoth/tools"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/guard"
)

// Tool, Result, and Registry are fintan's Context-bound instantiations of the
// shared azoth/tools contract.
type (
	Tool     = aztools.Tool[Context]
	Result   = aztools.Result
	Registry = aztools.Registry[Context]
)

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return aztools.NewRegistry[Context]() }

// Context is the conversation-scoped state threaded into every tool run.
//
// What is absent matters as much as what is here. There is no store of any
// kind: a tool holding a person's store could read every conversation and
// every persona's memory, and one holding the box's could read who is on it.
// The only memory reachable is a bank set, which holds exactly the banks the
// conversation's persona binds, so the containment is structural rather than
// a check somebody has to remember to write (TestContextHasNoStore).
type Context struct {
	// Banks is the memory this conversation may touch: its persona's own,
	// which it writes, and its person's "about me", which it only reads. nil
	// is default-deny, no recall and no remember, and is a designed state.
	Banks *bank.Set

	// Origin names what is doing the remembering, for the provenance stamped
	// on every record: conv:<id>. Empty when genuinely unknown, never
	// guessed, because provenance is the one field a cleanup can trust.
	Origin string

	// Persona and Conversation say where a reminder was set, so the notice
	// it becomes is shown to the devices that may see that persona and can
	// point back at the chat.
	Persona      string
	Conversation string

	// Reminders is the reminder seam, already bound to this conversation's
	// persona: through it a tool files, lists and cancels that persona's
	// reminders and can do nothing else. nil means the box keeps none, and
	// the tool says so.
	//
	// It is bound per conversation for the reason Banks is. A reminder's
	// body is something its person said under one persona, and a sibling
	// persona listing it would be reading across the wall memory keeps.
	Reminders Reminders

	// Calendar is its person's calendar. Unlike Reminders it is not narrowed
	// to the persona: a calendar belongs to a person, and all of their
	// personas read it and add to it. nil means this conversation has none,
	// and the tool says so.
	Calendar Calendar

	// Tasks is how a conversation proposes a task, bound to its persona as
	// Reminders is. nil in a run of a task: nothing that runs unattended
	// arranges anything further.
	Tasks Tasks

	// Forgetting is how a conversation asks for a memory to be removed. nil
	// in a run of a task, where nobody is there to be asked.
	Forgetting Forgetting

	// Quiet, set only in a run of a task, records that the run has nothing
	// its person needs to be told.
	Quiet func()

	// Pictures opens a picture of this conversation for its model. nil means
	// the conversation has none to open: its model cannot see, it is
	// disposable, or it is a run that was not given the tool.
	Pictures Pictures

	// Earlier is what was said in this conversation and has since left its
	// model's context. nil means nothing leaves it, or that the conversation
	// was not given the tool.
	Earlier Earlier

	// ResultBudget is how many bytes one tool result may hold before the
	// conversation loop cuts it. A tool that can return a part of something
	// long sizes its parts to it. Zero means the window is not known.
	ResultBudget int

	// Shell runs a command in this conversation's container. nil means the
	// conversation has none, which is every conversation of a person the
	// operator has not given containers, every disposable one, and every
	// run of a task that was not approved to have a shell.
	Shell ShellRunner
	// ShellTimeout bounds one command. Zero means DefaultShellTimeout.
	ShellTimeout time.Duration

	Clock func() time.Time // nil → time.Now

	// HTTP backs web_fetch. nil → the guarded client, which is what every
	// conversation gets; the field is how a test reaches its own server.
	HTTP *http.Client
}

// FetchClient returns the client a network-reading tool uses.
func (tc *Context) FetchClient(timeout time.Duration) *http.Client {
	if tc != nil && tc.HTTP != nil {
		return tc.HTTP
	}
	c := guard.Client(nil, nil)
	c.Timeout = timeout
	return c
}

// WithBanks returns a copy of the context bound to a different bank set,
// leaving the original untouched. The daemon builds one template and binds a
// copy per conversation, and a copy is what makes that safe: two
// conversations under different personas must not be able to reach each
// other's memory through a shared pointer.
func (tc *Context) WithBanks(banks *bank.Set) *Context {
	if tc == nil {
		return &Context{Banks: banks}
	}
	out := *tc
	out.Banks = banks
	return &out
}

// Now returns the context clock's time.
func (tc *Context) Now() time.Time {
	if tc == nil || tc.Clock == nil {
		return time.Now()
	}
	return tc.Clock()
}

func originOf(tc *Context) string {
	if tc == nil {
		return ""
	}
	return tc.Origin
}

// strArg extracts a required string argument.
func strArg(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing required argument %q", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("argument %q must be a string", key)
	}
	return s, nil
}
