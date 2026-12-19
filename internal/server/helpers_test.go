// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"sync"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// call builds a scripted turn's single tool call.
func call(name, args string) []llm.ToolCall {
	return []llm.ToolCall{llmtest.Call("call-"+name, name, args)}
}

// switchClient is the model the rig's box talks to, replaceable mid-test.
type switchClient struct {
	mu sync.Mutex
	c  llm.ChatClient
}

func (s *switchClient) set(c llm.ChatClient) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.c = c
}

func (s *switchClient) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Event, error) {
	s.mu.Lock()
	c := s.c
	s.mu.Unlock()
	return c.Chat(ctx, req)
}

// blocking holds every model call until its gate closes, so a test can look
// at a box while a turn is running.
type blocking struct {
	inner llm.ChatClient
	gate  chan struct{}
}

func (b *blocking) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Event, error) {
	select {
	case <-b.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return b.inner.Chat(ctx, req)
}
