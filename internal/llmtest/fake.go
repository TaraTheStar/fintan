// SPDX-License-Identifier: AGPL-3.0-or-later

// Package llmtest provides a scripted ChatClient fake for agent tests.
package llmtest

import (
	"context"
	"sync"

	"github.com/TaraTheStar/azoth/llm"
)

// Turn scripts one Chat call: text deltas, then tool calls, then done.
type Turn struct {
	Text      string
	ToolCalls []llm.ToolCall
	// Reasoning, when set, is emitted as thinking before the text.
	Reasoning string
	// Finish replaces the finish reason, for a stream the client cut short.
	Finish string
	Err    error // emitted as an error event instead, when set
	// Usage, when non-zero, is emitted as an EventUsage before done — the
	// provider-reported token count a real endpoint sends in its trailing
	// chunk. Left zero the turn reports none, which is the other real case:
	// some llama.cpp builds send no usage at all, and anything budgeting
	// against a context window has to cope with both.
	Usage llm.MessageUsage
	// Timings, when set, rides on the done event, as the OpenAI client's
	// does.
	Timings *llm.Timings
}

// Call builds a tool-call literal compactly; tests construct many.
func Call(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
}

// Fake replays scripted turns in order. After the script runs out it
// emits a plain "done" with no content, so runaway loops terminate.
type Fake struct {
	mu    sync.Mutex
	Turns []Turn
	// Requests records every message slice Chat was called with.
	Requests [][]llm.Message
	// Offered records the names of the tools each call was offered.
	Offered [][]string
}

// Chat implements llm.ChatClient.
func (f *Fake) Chat(_ context.Context, req llm.ChatRequest) (<-chan llm.Event, error) {
	f.mu.Lock()
	f.Requests = append(f.Requests, req.Messages)
	names := make([]string, 0, len(req.Tools))
	for _, t := range req.Tools {
		names = append(names, t.Function.Name)
	}
	f.Offered = append(f.Offered, names)
	var turn Turn
	if len(f.Turns) > 0 {
		turn = f.Turns[0]
		f.Turns = f.Turns[1:]
	}
	f.mu.Unlock()

	ch := make(chan llm.Event, 4)
	go func() {
		defer close(ch)
		if turn.Err != nil {
			ch <- llm.Event{Type: llm.EventError, Error: turn.Err}
			return
		}
		if turn.Reasoning != "" {
			ch <- llm.Event{Type: llm.EventReasoningDelta, Text: turn.Reasoning}
		}
		if turn.Text != "" {
			ch <- llm.Event{Type: llm.EventTextDelta, Text: turn.Text}
		}
		finish := "stop"
		if len(turn.ToolCalls) > 0 {
			finish = "tool_calls"
			ch <- llm.Event{Type: llm.EventToolCallComplete, ToolCalls: turn.ToolCalls}
		}
		if !turn.Usage.Empty() {
			ch <- llm.Event{Type: llm.EventUsage, Usage: turn.Usage}
		}
		if turn.Finish != "" {
			finish = turn.Finish
		}
		ch <- llm.Event{Type: llm.EventDone, FinishReason: finish, Timings: turn.Timings}
	}()
	return ch, nil
}

// compile-time assertion
var _ llm.ChatClient = (*Fake)(nil)
