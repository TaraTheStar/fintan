// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// Condensing takes words out of what the model is sent and never out of the
// store, so a conversation can be given back its own.

// earlier is the seam through which one conversation's tools read what has
// left its context. It is used inside a turn only, under the lock that
// serialises turns.
type earlier struct{ agent *Agent }

// Gone implements tools.Earlier. What the model still has whole is left out:
// finding it again would spend context on what is already there.
func (e earlier) Gone() ([]tools.EarlierMessage, error) {
	said, err := e.said()
	if err != nil {
		return nil, err
	}
	a := e.agent
	at := map[int64]int{}
	for i, id := range a.histIDs {
		if id > 0 {
			at[id] = i
		}
	}
	var out []tools.EarlierMessage
	for _, m := range said {
		if i, held := at[m.ID]; held && whole(a.history[i], fromStored(m)) {
			continue
		}
		if em := inFull(m); em.Text != "" {
			out = append(out, em)
		}
	}
	return out, nil
}

// Message implements tools.Earlier. The store is asked for this agent's own
// conversation, so a number from another is no number here.
func (e earlier) Message(number int64) (tools.EarlierMessage, error) {
	said, err := e.said()
	if err != nil {
		return tools.EarlierMessage{}, err
	}
	for _, m := range said {
		if em := inFull(m); m.ID == number && em.Text != "" {
			return em, nil
		}
	}
	return tools.EarlierMessage{}, errors.New("this conversation has no message with that number")
}

// said is the conversation without the tool's own calls and results, which
// only repeat the rest of it.
func (e earlier) said() ([]person.Message, error) {
	all, err := e.agent.store.Said(e.agent.conversation)
	if err != nil {
		return nil, errors.New("the earlier part of this conversation could not be read")
	}
	return slices.DeleteFunc(all, func(m person.Message) bool {
		return m.Role == "tool" && m.Name == tools.RereadToolName
	}), nil
}

// whole reports whether a message in the history still has all of its words.
// Condensing replaces a result, shortens a call's arguments, or puts a line
// for a picture after what was said, and only the last leaves it whole.
func whole(held, stored llm.Message) bool {
	return strings.HasPrefix(held.Content, stored.Content) &&
		slices.EqualFunc(held.ToolCalls, stored.ToolCalls, func(a, b llm.ToolCall) bool {
			return a.Function.Arguments == b.Function.Arguments
		})
}

// inFull writes out a stored message, with the calls it made.
func inFull(m person.Message) tools.EarlierMessage {
	out := tools.EarlierMessage{Number: m.ID, At: m.At, Text: strings.TrimSpace(m.Content)}
	switch m.Role {
	case "user":
		out.Who = "your person"
	case "tool":
		out.Who = "result of " + m.Name
	default:
		out.Who = "you"
	}
	for _, c := range fromStored(m).ToolCalls {
		if c.Function.Name == tools.RereadToolName {
			continue
		}
		out.Text = strings.TrimSpace(out.Text + "\n\n" + callInFull(c))
	}
	return out
}

// callInFull writes a call with its arguments as the text they hold. In JSON
// a script is one line of escapes, which no words of it would match.
func callInFull(c llm.ToolCall) string {
	var args map[string]any
	if json.Unmarshal([]byte(c.Function.Arguments), &args) != nil {
		return fmt.Sprintf("Called %s: %s", c.Function.Name, c.Function.Arguments)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Called %s", c.Function.Name)
	for _, k := range slices.Sorted(maps.Keys(args)) {
		v, isText := args[k].(string)
		if !isText {
			raw, _ := json.Marshal(args[k])
			v = string(raw)
		}
		fmt.Fprintf(&b, "\n%s: %s", k, v)
	}
	return b.String()
}

// keepWords gives a conversation the seam to its earlier words, if it is
// offered the tool that uses one, and takes the tool from one in which
// nothing is ever condensed.
func (a *Agent) keepWords() {
	if !a.rereads() {
		return
	}
	if a.store == nil || a.budget() == 0 {
		a.registry = a.registry.Without(tools.RereadToolName)
		return
	}
	tc := tools.Context{}
	if a.toolCtx != nil {
		tc = *a.toolCtx
	}
	tc.Earlier = earlier{agent: a}
	a.toolCtx = &tc
}

// rereads reports whether this conversation is offered the tool.
func (a *Agent) rereads() bool {
	if a.registry == nil {
		return false
	}
	_, offered := a.registry.Get(tools.RereadToolName)
	return offered
}

// rereadHint ends the line that stands in for a cleared result, saying how to
// have it back.
func (a *Agent) rereadHint(tool string, i int) string {
	if tool == tools.RereadToolName || !a.rereads() || a.histIDs[i] == 0 {
		return ""
	}
	return fmt.Sprintf("; %s message %d to have it back", tools.RereadToolName, a.histIDs[i])
}

// rereadNote tells the model, beside a summary, that the words it stands for
// can still be had.
func (a *Agent) rereadNote() string {
	if !a.rereads() {
		return ""
	}
	return "The exact words of those turns are kept. If you need one that the summary\nleaves out, look for it with `" + tools.RereadToolName + "`.\n\n"
}
