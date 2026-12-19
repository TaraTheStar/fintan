// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"errors"

	"github.com/TaraTheStar/azoth/llm"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/person"
)

// KindModel says which model a conversation is now answered by: its person
// chose another, or the one it was on is no longer theirs to use and it went
// back to the default.
const KindModel = "model" // {model, label, reverted}

// Model is one model the box offers. The configuration lists them: the
// endpoint does not say how large each window is, and the list is how an
// operator decides what is offered.
type Model struct {
	// Name is the model's name at the endpoint, which is also how a
	// conversation and an offer name it.
	Name string
	// Label is what the page calls it.
	Label string
	// ContextWindow is its window in tokens, and CompactAt how full that is,
	// in percent, when a conversation on it is condensed.
	ContextWindow int
	CompactAt     int
	// Vision says it can see pictures, which the endpoint does not.
	Vision bool
	// Restricted keeps it from everyone but the operator until the operator
	// offers it to a person. The default is never restricted.
	Restricted bool
	// Default marks the model a new conversation starts on and the one
	// that runs with nobody there.
	Default bool
	// Client reaches it. New wraps it so that one call runs at a time
	// across every model: a server that holds one model in memory would
	// otherwise be asked to hold two.
	Client llm.ChatClient
}

// ErrNoSuchModel is returned when a conversation is pointed at a model the
// box does not list or its person is not offered. The two are one answer on
// purpose: a person not offered a model is not told it exists.
var ErrNoSuchModel = errors.New("that model is not offered here")

// Models lists every model the box offers, the default first.
func (d *Daemon) Models() []Model { return d.models }

func (d *Daemon) model(name string) (Model, bool) {
	for _, m := range d.models {
		if m.Name == name || (name == "" && m.Default) {
			return m, true
		}
	}
	return Model{}, false
}

// mayUse reports whether a person may use a listed model.
func (d *Daemon) mayUse(p box.Person, m Model) (bool, error) {
	if !m.Restricted || p.Operator {
		return true, nil
	}
	return d.Box.ModelOffered(p.ID, m.Name)
}

// ModelsFor lists the models a person is offered, the default first.
func (d *Daemon) ModelsFor(personID string) ([]Model, error) {
	p, err := d.Box.Person(personID)
	if err != nil {
		return nil, err
	}
	var out []Model
	for _, m := range d.models {
		ok, err := d.mayUse(p, m)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// choose is Live's Chooser, and the one place a conversation's model
// is decided. It runs whenever a conversation's Agent is built, so a model
// that left the list or was taken back from its person is caught here
// however that came about: the conversation goes back to the default and
// says so.
func (h *Home) choose(conversation string) (agent.ModelChoice, error) {
	d := h.daemon
	def, _ := d.model("")
	name, err := h.Store.ConversationModel(conversation)
	if err != nil {
		return agent.ModelChoice{}, err
	}
	m := def
	if name != "" {
		listed, ok := d.model(name)
		if ok {
			p, err := d.Box.Person(h.person)
			if err != nil {
				return agent.ModelChoice{}, err
			}
			if ok, err = d.mayUse(p, listed); err != nil {
				return agent.ModelChoice{}, err
			}
		}
		if ok {
			m = listed
		} else {
			// A finished conversation or a run cannot be changed and never
			// answers again, so only an open one is put back.
			if err := h.Store.SetConversationModel(conversation, ""); err != nil && !errors.Is(err, person.ErrEnded) {
				return agent.ModelChoice{}, err
			}
			h.Bus.PublishFor(conversation, KindModel, map[string]any{"model": "", "label": def.Label, "reverted": true})
		}
	}
	return agent.ModelChoice{Client: m.Client, ContextWindow: m.ContextWindow, CompactAt: m.CompactAt, Label: m.Label, Vision: m.Vision}, nil
}

// SetModel changes the model a conversation is answered by, between turns.
// An empty name is the default.
func (h *Home) SetModel(conversation, name string) error {
	d := h.daemon
	m, ok := d.model(name)
	if ok {
		p, err := d.Box.Person(h.person)
		if err != nil {
			return err
		}
		if ok, err = d.mayUse(p, m); err != nil {
			return err
		}
	}
	if !ok {
		return ErrNoSuchModel
	}
	h.mu.Lock()
	busy := h.busy[conversation] != nil || h.runs[conversation] != nil
	h.mu.Unlock()
	if busy {
		return ErrBusy
	}
	stored := m.Name
	if m.Default {
		// The default is kept as "whatever the default is", so the
		// conversation follows it when the operator changes it.
		stored = ""
	}
	if err := h.Store.SetConversationModel(conversation, stored); err != nil {
		return err
	}
	// The live Agent was built for the old model and its window.
	h.Live.Forget(conversation)
	h.Bus.PublishFor(conversation, KindModel, map[string]any{"model": stored, "label": m.Label})
	return nil
}

// ModelWithdrawn drops the live Agents of conversations on a model that has
// just been taken back from this person, so that each is decided again, and
// put back on the default, at its next turn. A turn already running
// finishes on the model it started with.
func (h *Home) ModelWithdrawn(name string) error {
	// Read without its person's key: the operator takes a model back
	// whether or not they are there.
	convs, err := h.Store.ConversationStates()
	if err != nil {
		return err
	}
	for _, c := range convs {
		if c.Model == name && !c.Ended {
			h.Live.Forget(c.ID)
		}
	}
	return nil
}
