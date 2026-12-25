// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// body returns content of roughly n estimated tokens. llm.Estimate is a
// 4-characters-per-token heuristic, so this is exact enough to write budget
// tests against without pinning them to the heuristic's arithmetic.
func body(n int) string { return strings.Repeat("x", n*4) }

// A window nobody configured leaves compaction off entirely — the whole
// transcript is replayed. The failure this guards is a default window that
// starts silently summarising people's chats when nobody set one.
func TestInputBudgetOffWithoutWindow(t *testing.T) {
	if got := InputBudget(0, 4096); got != 0 {
		t.Fatalf("no window should disable compaction, got budget %d", got)
	}
	// A window that cannot even hold its own output reservation has no budget
	// to defend. Off is the honest answer; the alternative is compacting on
	// every single turn and never getting under.
	if got := InputBudget(2048, 4096); got != 0 {
		t.Fatalf("window below the output reservation should disable, got %d", got)
	}
	// window − max_tokens − margin, margin = max(1024, window/16).
	if got, want := InputBudget(32768, 4096), 32768-4096-2048; got != want {
		t.Fatalf("budget = %d, want %d", got, want)
	}
}

// A tool result may never be replayed without the assistant message that
// asked for it: OpenAI-compatible servers reject the request outright, so a
// cut through a tool group does not degrade the chat, it breaks it.
func TestPinFromKeepsToolGroupIntact(t *testing.T) {
	a := &Agent{contextWindow: 8192}
	a.history = []llm.Message{
		{Role: "user", Content: body(10)},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1"}}},
		{Role: "tool", ToolCallID: "c1", Content: body(1200)},
		{Role: "tool", ToolCallID: "c1", Content: body(1200)},
	}
	cut := a.pinFrom(TailBudget(InputBudget(8192, 1024)))
	if cut > 0 && a.history[cut].Role == "tool" {
		t.Fatalf("cut at %d lands on a tool message, orphaning it from its call", cut)
	}
}

// The trap the tail-anchor exists for, and the reason it is applied last.
//
// Aligning backward off a tool group can step straight over the person's
// most recent message. It then lands in the summarised block, where the
// summary preamble declares everything already handled — so the live request
// vanishes and the chat answers the message before it, or nothing at all.
func TestPinFromNeverStrandsLastUserMessage(t *testing.T) {
	a := &Agent{contextWindow: 8192}
	a.history = []llm.Message{
		{Role: "user", Content: body(10)},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1"}}},
		{Role: "tool", ToolCallID: "c1", Content: body(500)},
		{Role: "user", Content: body(10)}, // the live request
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c2"}}},
		{Role: "tool", ToolCallID: "c2", Content: body(3000)}, // fills the tail alone
	}
	cut := a.pinFrom(TailBudget(InputBudget(8192, 1024)))

	lastUser := -1
	for i, m := range a.history {
		if m.Role == "user" {
			lastUser = i
		}
	}
	if lastUser < cut {
		t.Fatalf("last user message at %d is inside the compacted block (cut %d): "+
			"the summary would report the live request as already handled", lastUser, cut)
	}
}

// Reclaiming works forward of the user anchor on purpose. One message from the
// person opening many rounds of fetched pages puts every one of those outputs
// after the last user message — a user-anchored reclaim would find nothing to clear
// in exactly the case the tier exists for.
func TestReclaimReachesPastTheLastUserMessage(t *testing.T) {
	a := &Agent{contextWindow: 8192}
	a.history = []llm.Message{{Role: "user", Content: body(10)}}
	for i := 0; i < 12; i++ {
		a.history = append(a.history,
			llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c"}}},
			llm.Message{Role: "tool", ToolCallID: "c", Name: "web_fetch", Content: body(600)})
	}
	if from := a.reclaimFrom(); from <= 1 {
		t.Fatalf("reclaim boundary %d does not reach past the opening user message", from)
	}
	if n := a.reclaimToolOutputs(a.reclaimFrom()); n == 0 {
		t.Fatal("reclaimed nothing from a run that is entirely tool output")
	}
}

// A round with more results than the protected tail holds is still waiting to
// be read when the conversation is condensed, so all of it stays. Once the
// model has answered, it is reclaimed like any other.
func TestReclaimLeavesARoundNotYetRead(t *testing.T) {
	a := &Agent{contextWindow: 8192}
	round := func(n int) {
		calls := make([]llm.ToolCall, n)
		for i := range calls {
			calls[i].ID = fmt.Sprint(i)
		}
		a.history = append(a.history, llm.Message{Role: "assistant", ToolCalls: calls})
		for i := range calls {
			a.history = append(a.history, llm.Message{Role: "tool", ToolCallID: calls[i].ID, Name: "web_fetch", Content: body(600)})
		}
	}
	a.history = []llm.Message{{Role: "user", Content: body(10)}}
	round(3)
	round(2 * reclaimProtectTail)
	if n := a.reclaimToolOutputs(a.reclaimFrom()); n != 3 {
		t.Fatalf("cleared %d outputs, want the 3 of the round already read", n)
	}
	a.history = append(a.history, llm.Message{Role: "assistant", Content: "Read."})
	if n := a.reclaimToolOutputs(a.reclaimFrom()); n == 0 {
		t.Fatal("a round that was read is never reclaimed")
	}
}

// Reclaiming replaces the body, keeps the row, says what the call was, and
// does not re-clear on a second crossing.
func TestReclaimToolOutputs(t *testing.T) {
	a := &Agent{contextWindow: 8192}
	a.history = []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{
			llm.ToolCall{ID: "c1", Function: llm.FunctionCall{Name: "web_fetch", Arguments: `{"url":"https://example.com/nope"}`}},
		}},
		{Role: "tool", ToolCallID: "c1", Name: "web_fetch", Content: body(500)},
		{Role: "tool", ToolCallID: "c9", Name: "recall", Content: "short"},
	}
	n := a.reclaimToolOutputs(len(a.history))
	if n != 1 {
		t.Fatalf("cleared %d outputs, want 1 (the short one is not worth the cache invalidation)", n)
	}
	got := a.history[1].Content
	if !strings.Contains(got, "web_fetch") || !strings.Contains(got, "https://example.com/nope") {
		t.Fatalf("placeholder %q drops what the call was about", got)
	}
	if a.history[2].Content != "short" {
		t.Fatal("a short output was cleared for no gain")
	}
	// The row survives — clearing must never orphan the call that produced it.
	if a.history[1].Role != "tool" || a.history[1].ToolCallID != "c1" {
		t.Fatal("reclaim altered the message's identity, not just its body")
	}
	if again := a.reclaimToolOutputs(len(a.history)); again != 0 {
		t.Fatalf("second pass cleared %d already-cleared outputs", again)
	}
}

// A tool call's arguments go back to the provider verbatim. Slicing the JSON
// at a byte offset leaves an unterminated string, strict servers reject the
// call as malformed, and — because the broken message is now *in the
// conversation* — every following turn re-sends it and fails identically. The
// conversation is wedged until someone edits the database by hand.
func TestShrinkArgsJSONStaysParseable(t *testing.T) {
	long := strings.Repeat("a", 5000)
	cases := []string{
		`{"body":"` + long + `"}`,
		`{"url":"https://example.com/a","body":"` + long + `","limit":420,"force":true}`,
		`{"nested":{"deep":["` + long + `","short"]}}`,
		`{"unicode":"` + strings.Repeat("日", 3000) + `"}`,
		`{"markup":"<div> & </div>"}`,
	}
	for _, in := range cases {
		out := shrinkArgsJSON(in, 200)
		var v any
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("shrunk arguments are not valid JSON: %v\ninput:  %.80s\noutput: %.200s", err, in, out)
		}
		if len(out) >= len(in) && len(in) > 400 {
			t.Fatalf("shrinking did not shrink: %d -> %d", len(in), len(out))
		}
	}

	// Small values survive: an address or a flag identifies the call and is
	// already small.
	out := shrinkArgsJSON(`{"url":"https://example.com/a","limit":420,"force":true}`, 200)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if m["url"] != "https://example.com/a" || m["force"] != true {
		t.Fatalf("shrinking mangled small values: %v", m)
	}

	// Some backends do not use JSON arguments at all. A value neither we nor
	// the server can parse is worse than a long one.
	if got := shrinkArgsJSON("not json at all", 4); got != "not json at all" {
		t.Fatalf("non-JSON arguments were rewritten to %q", got)
	}
}

// Escaping is off so what a call carried stays readable in the summary; the
// result still has to parse.
func TestShrinkArgsJSONKeepsMarkupUnescaped(t *testing.T) {
	out := shrinkArgsJSON(`{"body":"the page wraps it in a <div> & nothing else"}`, 200)
	if strings.Contains(out, `\u003c`) {
		t.Fatalf("HTML-escaped the arguments, making them unreadable in the summary: %s", out)
	}
	if !strings.Contains(out, `<div>`) {
		t.Fatalf("the markup did not survive re-serialisation: %s", out)
	}
	var v any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
}

// The cheap tier clearing the budget must skip the expensive one entirely —
// that is the whole reason it runs first.
func TestReclaimAloneSkipsSummariser(t *testing.T) {
	fake := &llmtest.Fake{}
	a := &Agent{
		client:        fake,
		contextWindow: 8192,
		maxTokens:     1024,
		bus:           bus.New(),
	}
	// Well past the budget, and all of it in clearable tool output.
	a.history = []llm.Message{{Role: "user", Content: body(10)}}
	for i := 0; i < 20; i++ {
		a.history = append(a.history,
			llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c"}}},
			llm.Message{Role: "tool", ToolCallID: "c", Name: "web_fetch", Content: body(400)})
	}
	a.histIDs = make([]int64, len(a.history))

	a.maybeCompact(context.Background())

	if len(fake.Requests) != 0 {
		t.Fatalf("summariser was called %d time(s) after reclaim should have sufficed", len(fake.Requests))
	}
	if used, budget := a.used(), InputBudget(8192, 1024); used >= budget {
		t.Fatalf("reclaim left the context at %d, over the %d budget", used, budget)
	}
}

// Under budget, nothing happens at all. The ordinary case is the one that must
// stay free.
func TestNoCompactionUnderBudget(t *testing.T) {
	fake := &llmtest.Fake{}
	a := &Agent{client: fake, contextWindow: 32768, maxTokens: 1024, bus: bus.New()}
	a.history = []llm.Message{
		{Role: "user", Content: body(10)},
		{Role: "assistant", Content: body(10)},
	}
	a.histIDs = make([]int64, len(a.history))
	before := len(a.history)

	a.maybeCompact(context.Background())

	if len(a.history) != before || len(fake.Requests) != 0 {
		t.Fatal("compacted a conversation that was comfortably inside the window")
	}
}

// A summariser that fails must not take the turn down with it. The chat
// proceeds over budget — degraded, and the provider may still accept it —
// which beats failing a turn the person is waiting on.
func TestSummariserFailureIsNonFatal(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Err: errors.New("endpoint down")}}}
	a := &Agent{client: fake, contextWindow: 8192, maxTokens: 1024, bus: bus.New()}
	// Conversation, not tool output, so reclaim cannot rescue it.
	a.history = []llm.Message{}
	for i := 0; i < 15; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(300)},
			llm.Message{Role: "assistant", Content: body(300)})
	}
	a.histIDs = make([]int64, len(a.history))
	before := append([]llm.Message(nil), a.history...)

	a.maybeCompact(context.Background())

	if len(a.history) != len(before) {
		t.Fatalf("history was rewritten despite the summariser failing: %d -> %d", len(before), len(a.history))
	}
	if a.compactRetryAfter.IsZero() {
		t.Fatal("no cooldown set — a failing summariser would be retried every round for the rest of the turn")
	}

	// And the cooldown holds: a second crossing in the same turn must not call
	// the summariser again.
	fake.Turns = []llmtest.Turn{{Text: "a summary"}}
	a.maybeCompact(context.Background())
	if len(fake.Requests) != 1 {
		t.Fatalf("summariser called %d times; the cooldown did not hold", len(fake.Requests))
	}
}

// The summary replaces the older block, keeps the recent turns verbatim, and
// arrives wearing the framing that stops the model reading it as a to-do list.
func TestSummariseReplacesBlockAndFramesIt(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "## Active task\nMigrating the schema."}}}
	a := &Agent{client: fake, contextWindow: 8192, maxTokens: 1024, bus: bus.New()}
	for i := 0; i < 15; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(300)},
			llm.Message{Role: "assistant", Content: body(300)})
	}
	a.history = append(a.history, llm.Message{Role: "user", Content: "the live request"})
	a.histIDs = make([]int64, len(a.history))

	a.maybeCompact(context.Background())

	if len(a.history) == 0 || a.history[0].Role != "system" {
		t.Fatal("compacted history does not open with the summary")
	}
	head := a.history[0].Content
	if !strings.Contains(head, "BACKGROUND ONLY") || !strings.Contains(head, "Migrating the schema") {
		t.Fatalf("summary is missing its framing or its content: %.200s", head)
	}
	// The framing is the whole defence against a summary being re-executed.
	for _, must := range []string{"Do not answer questions it mentions", "AFTER this summary"} {
		if !strings.Contains(head, must) {
			t.Fatalf("summary preamble is missing %q", must)
		}
	}
	last := a.history[len(a.history)-1]
	if last.Content != "the live request" {
		t.Fatalf("the live request did not survive compaction: %q", last.Content)
	}
	// histIDs must stay the same length as history or every later compaction
	// indexes into the wrong message.
	if len(a.histIDs) != len(a.history) {
		t.Fatalf("histIDs (%d) and history (%d) fell out of step", len(a.histIDs), len(a.history))
	}
}

// The provider's own count includes the tool schemas that ride every request
// and that the message heuristic cannot see. Anchoring on it is the difference
// between a budget that tracks the real prompt and one that reads low by the
// size of the tool set.
func TestUsageAnchorBeatsHeuristic(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{Text: "hello", Usage: llm.MessageUsage{InputTokens: 5000}},
	}}
	a, _, _, _ := testAgent(t, fake, 5)
	a.contextWindow = 32768
	a.maxTokens = 1024

	if err := a.Submit(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if a.lastUsage != 5000 {
		t.Fatalf("usage anchor is %d, want the reported 5000", a.lastUsage)
	}
	// Two short messages are nowhere near 5000 tokens by the heuristic; the
	// anchored figure has to dominate.
	if got := a.used(); got < 5000 {
		t.Fatalf("used() = %d, below the reported prompt size — the anchor was ignored", got)
	}
	// An endpoint that reports nothing must still produce a usable figure.
	a.lastUsage, a.lastUsageAt = 0, 0
	if got := a.used(); got <= 0 {
		t.Fatalf("unanchored estimate = %d, want a hand count", got)
	}
}

// The unanchored estimate has to include the tool schemas, or it reads low by
// exactly the thing that made anchoring necessary.
func TestEstimateCountsToolDefinitions(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(tools.RememberTool{})
	reg.Register(tools.RecallTool{})
	a := &Agent{registry: reg, system: "sys"}
	if got := a.toolDefEstimate(); got <= 0 {
		t.Fatalf("tool definitions estimated at %d tokens", got)
	}
	bare := &Agent{system: "sys"}
	if a.estimateAll() <= bare.estimateAll() {
		t.Fatal("estimate ignores the tool schemas that ride every request")
	}
}

// A compaction has to survive a restart, or the daemon reloads a transcript
// the window cannot hold and compacts it again on the first turn — paying for
// the same summary every bounce.
func TestCompactionSurvivesReload(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))

	for i := 0; i < 6; i++ {
		if _, err := st.AppendMessage(c, person.Message{Role: "user", Content: body(300)}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AppendMessage(c, person.Message{Role: "assistant", Content: body(300)}); err != nil {
			t.Fatal(err)
		}
	}
	covers, err := st.LastMessageID(c)
	if err != nil {
		t.Fatal(err)
	}
	tailID, err := st.AppendMessage(c, person.Message{Role: "user", Content: "after the boundary"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendCompaction(c, "SUMMARY", covers); err != nil {
		t.Fatal(err)
	}

	msgs, err := st.Messages(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("replay has %d messages, want the summary plus the one message after it", len(msgs))
	}
	if msgs[0].Role != "system" || msgs[0].Content != "SUMMARY" {
		t.Fatalf("replay does not open with the summary: %+v", msgs[0])
	}
	if msgs[1].ID != tailID || msgs[1].Content != "after the boundary" {
		t.Fatalf("the message after the boundary did not survive: %+v", msgs[1])
	}

	// And the archive is untouched: the person still reads everything.
	all, _, err := st.Transcript(c, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 13 {
		t.Fatalf("transcript has %d messages, want all 13 — compaction must bound the context, not the archive", len(all))
	}
	for _, m := range all {
		if m.Content == "SUMMARY" {
			t.Fatal("the compaction summary leaked into the person's transcript")
		}
	}
}

// A second compaction folds the first summary forward rather than losing it a
// generation at a time.
func TestSecondCompactionSupersedesTheFirst(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))

	for i := 0; i < 4; i++ {
		if _, err := st.AppendMessage(c, person.Message{Role: "user", Content: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := st.LastMessageID(c)
	if err := st.AppendCompaction(c, "FIRST", first); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(c, person.Message{Role: "user", Content: "later"}); err != nil {
		t.Fatal(err)
	}
	second, _ := st.LastMessageID(c)
	if err := st.AppendCompaction(c, "SECOND", second); err != nil {
		t.Fatal(err)
	}

	msgs, err := st.Messages(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "SECOND" {
		t.Fatalf("replay = %+v, want only the newest summary", msgs)
	}
}

// renderBlock hands an earlier summary to the summariser whole, so what it
// holds can be carried forward instead of eroding one compaction at a time.
func TestRenderBlockCarriesAnEarlierSummary(t *testing.T) {
	got := renderBlock([]llm.Message{
		{Role: "system", Content: "earlier summary text"},
		{Role: "user", Content: "then this"},
	})
	if !strings.Contains(got, "earlier summary text") {
		t.Fatalf("earlier summary was dropped before the summariser saw it: %q", got)
	}
}

// The whole path through the daemon's own wiring: a chat held past its window
// compacts, the boundary lands in the store, a fresh Live reloads the
// compacted context rather than the transcript — and the person can still
// read every word that was ever said.
//
// The unit tests above each pin one mechanism. This one pins that they are
// wired to each other, which is the part no unit test can see.
func TestChamberCompactsAndReloads(t *testing.T) {
	long := body(400)
	fake := &llmtest.Fake{}
	for i := 0; i < 12; i++ {
		fake.Turns = append(fake.Turns, llmtest.Turn{Text: long})
	}

	st := testStore(t)
	conversation := testConversation(t, st, testPersona(t, st, "scribe"))
	opts := LiveOptions{Options: Options{
		Client:        fake,
		Registry:      tools.NewRegistry(),
		Store:         st,
		Bus:           bus.New(),
		ToolCtx:       &tools.Context{},
		ContextWindow: 8192,
		MaxTokens:     1024,
	},
		// A prompt of its own, so that how long the box's is decides nothing
		// about when this conversation is condensed.
		Bind: func(string) (Binding, error) { return Binding{System: "You are a persona."}, nil },
	}
	ch := NewLive(opts)

	ctx := context.Background()
	for i := 0; i < 11; i++ {
		if err := ch.Submit(ctx, conversation, long); err != nil {
			t.Fatal(err)
		}
	}
	// The last exchange is the summariser's, so ask once more with a line we
	// can look for on the other side of the boundary.
	fake.Turns = append(fake.Turns, llmtest.Turn{Text: "acknowledged"})
	if err := ch.Submit(ctx, conversation, "the live request"); err != nil {
		t.Fatal(err)
	}

	live, err := ch.Open(conversation)
	if err != nil {
		t.Fatal(err)
	}
	if len(live.history) == 0 || live.history[0].Role != "system" {
		t.Fatalf("chat never compacted: %d messages, first role %q",
			len(live.history), live.history[0].Role)
	}
	if len(live.histIDs) != len(live.history) {
		t.Fatalf("histIDs (%d) and history (%d) fell out of step", len(live.histIDs), len(live.history))
	}

	// A fresh Live over the same store — the restart case.
	reloaded := NewLive(opts)
	cold, err := reloaded.Open(conversation)
	if err != nil {
		t.Fatal(err)
	}
	if len(cold.history) == 0 || cold.history[0].Role != "system" {
		t.Fatal("a restart reloaded the raw transcript instead of the compacted context")
	}
	if len(cold.history) >= 24 {
		t.Fatalf("reloaded %d messages — the boundary was not honoured", len(cold.history))
	}
	if last := cold.history[len(cold.history)-1]; !strings.Contains(last.Content, "acknowledged") {
		t.Fatalf("the most recent turn did not survive the reload: %q", last.Content)
	}

	// And the archive is whole: every word the person ever sent is still
	// readable, whatever the model is now replaying.
	all, _, err := st.Transcript(conversation, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var users int
	for _, m := range all {
		if m.Role == "user" {
			users++
		}
		if strings.Contains(m.Content, "BACKGROUND ONLY") {
			t.Fatal("the compaction summary leaked into the person's transcript")
		}
	}
	if users != 12 {
		t.Fatalf("transcript has %d of the person's messages, want all 12 — compaction must not touch the archive", users)
	}
}

// The tail scales with the budget instead of hitting a fixed ceiling.
//
// This is a regression test for a constant: an absolute cap mis-scales in the
// direction that hurts. At a 256K window, a
// fixed 8K tail would fire the first compaction near 240K and leave 8K behind
// — a compaction that discards ninety-five per cent of the conversation is the
// failure the whole file exists to prevent, reached from the other side.
func TestTailScalesWithBudget(t *testing.T) {
	big := InputBudget(262144, 4096)
	if got := TailBudget(big); got < big/3 {
		t.Fatalf("tail is %d tokens of a %d budget — a compaction here throws away most of the chat", got, big)
	}
	// Small windows still land on a usable floor rather than nothing.
	if got := TailBudget(InputBudget(8192, 1024)); got < tailFloor {
		t.Fatalf("tail %d fell below the floor", got)
	}
	// And the summary is allowed to grow with the block it is replacing,
	// rather than compressing a very large compaction into the same paragraph
	// a small one gets.
	if small, large := summaryBudget(5_000, big), summaryBudget(200_000, big); large <= small {
		t.Fatalf("summary budget did not scale: %d for a small block, %d for a large one", small, large)
	}
}

// A compaction on a large window keeps most of the conversation verbatim.
// The unit above checks the arithmetic; this checks it survives contact with
// pinFrom's alignment and anchoring.
func TestLargeWindowKeepsMostOfTheConversation(t *testing.T) {
	budget := InputBudget(262144, 4096)
	a := &Agent{contextWindow: 262144, maxTokens: 4096}
	for i := 0; i < 400; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(300)},
			llm.Message{Role: "assistant", Content: body(300)})
	}
	total := llm.Estimate(a.history)
	cut := a.pinFrom(TailBudget(budget))
	kept := llm.Estimate(a.history[cut:])
	if kept < total/3 {
		t.Fatalf("kept %d of %d tokens verbatim — too much of the conversation is being summarised away", kept, total)
	}
}

// A requested compaction runs whatever the current size — the person asked,
// so the budget is not the question.
func TestForcedCompactIgnoresTheBudget(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "## Active task\nnothing much"}}}
	a := &Agent{client: fake, contextWindow: 262144, maxTokens: 4096, bus: bus.New()}
	// Nowhere near the 241K budget: an automatic pass would decline outright.
	for i := 0; i < 40; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(50)},
			llm.Message{Role: "assistant", Content: body(50)})
	}
	a.histIDs = make([]int64, len(a.history))

	before := len(a.history)
	a.maybeCompact(context.Background())
	if len(a.history) != before {
		t.Fatal("the automatic pass compacted a chat comfortably inside its budget")
	}

	res, err := a.Compact(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "summary" {
		t.Fatalf("forced compaction reported %q, want a summary", res.Reason)
	}
	if len(a.history) >= before {
		t.Fatalf("history did not shrink: %d -> %d", before, len(a.history))
	}
}

// A short chat has nothing worth collapsing, and saying so is a success. The
// failure this guards is a summary of three messages that says less than the
// three messages did.
func TestForcedCompactOnAShortChatDoesNothing(t *testing.T) {
	fake := &llmtest.Fake{}
	a := &Agent{client: fake, contextWindow: 262144, maxTokens: 4096, bus: bus.New()}
	a.history = []llm.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hello yourself"},
	}
	a.histIDs = make([]int64, len(a.history))

	res, err := a.Compact(context.Background(), "")
	if err != nil {
		t.Fatalf("a short chat should decline, not fail: %v", err)
	}
	if res.Reason != "" {
		t.Fatalf("reported %q, want nothing-to-do", res.Reason)
	}
	if len(fake.Requests) != 0 {
		t.Fatal("paid for a summariser call on a two-message chat")
	}
}

// With no window configured there is no budget to size a compaction against.
// Saying so beats inventing a second default that would then disagree with
// [model] context_window.
func TestForcedCompactSaysSoWhenCompactionIsOff(t *testing.T) {
	a := &Agent{client: &llmtest.Fake{}, bus: bus.New()} // no contextWindow
	_, err := a.Compact(context.Background(), "")
	if err == nil {
		t.Fatal("compacting with no window configured reported success")
	}
	if !strings.Contains(err.Error(), "[model] context_window") {
		t.Fatalf("error does not name the knob to set: %v", err)
	}
}

// A compaction that would not shrink the context is abandoned before it is
// written anywhere.
//
// The shape that produces it: a conversation whose last message from its
// person is far back, so the tail anchor lands the cut only a few messages in,
// and the preamble plus a floor-sized summary is *larger* than the few small
// messages it replaces. The chat comes out of the compaction bigger than it
// went in.
//
// Nothing upstream can predict how much prose the summariser will return, so
// this is the only place the question can be asked.
func TestCompactionNeverGrowsTheContext(t *testing.T) {
	// A summariser that is more verbose than the block it is replacing.
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: strings.Repeat("verbose. ", 400)}}}
	a := &Agent{client: fake, contextWindow: 262144, maxTokens: 4096, bus: bus.New()}
	a.history = []llm.Message{
		{Role: "user", Content: body(20)},
		{Role: "assistant", Content: body(20)},
		{Role: "assistant", Content: body(20)},
		{Role: "assistant", Content: body(20)},
	}
	a.histIDs = make([]int64, len(a.history))
	before := llm.Estimate(a.history)
	snapshot := append([]llm.Message(nil), a.history...)

	res, err := a.Compact(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "" {
		t.Fatalf("kept a compaction that grew the context: %+v", res)
	}
	if after := llm.Estimate(a.history); after > before {
		t.Fatalf("context grew: %d -> %d tokens", before, after)
	}
	if len(a.history) != len(snapshot) {
		t.Fatalf("history was rewritten by an abandoned compaction: %d -> %d",
			len(snapshot), len(a.history))
	}
	if len(a.histIDs) != len(a.history) {
		t.Fatal("histIDs fell out of step with history")
	}
}

// And the automatic path does not buy the same useless summary again at the top
// of every round.
func TestAbandonedSummarySetsTheCooldown(t *testing.T) {
	// Long enough that summary + tail exceeds nine tenths of the original,
	// which is what the guard rejects.
	verbose := llmtest.Turn{Text: strings.Repeat("verbose. ", 4000)}
	fake := &llmtest.Fake{Turns: []llmtest.Turn{verbose, verbose, verbose}}
	a := &Agent{client: fake, contextWindow: 8192, maxTokens: 1024, bus: bus.New()}
	for i := 0; i < 15; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(300)},
			llm.Message{Role: "assistant", Content: body(300)})
	}
	a.histIDs = make([]int64, len(a.history))

	a.maybeCompact(context.Background())
	first := len(fake.Requests)
	a.maybeCompact(context.Background())
	if len(fake.Requests) != first {
		t.Fatalf("summariser called again after an abandoned attempt: %d -> %d calls",
			first, len(fake.Requests))
	}
}

// A clear is a boundary with no summary. The live agent forgets at once, and
// a reload replays only what came after — while the transcript keeps every
// word and marks where the cut fell.
func TestClearCutsTheContextAndSurvivesReload(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "one"}, {Text: "two"}, {Text: "three"}}}
	st := testStore(t)
	conversation := testConversation(t, st, testPersona(t, st, "scribe"))
	opts := LiveOptions{Options: Options{
		Client:   fake,
		Registry: tools.NewRegistry(),
		Store:    st,
		Bus:      bus.New(),
		ToolCtx:  &tools.Context{},
	}}
	ch := NewLive(opts)
	ctx := context.Background()
	for _, say := range []string{"first", "second"} {
		if err := ch.Submit(ctx, conversation, say); err != nil {
			t.Fatal(err)
		}
	}

	res, err := ch.Clear(ctx, conversation)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "clear" || res.Cleared != 4 {
		t.Fatalf("clear reported %+v, want 4 messages let go", res)
	}
	live, _ := ch.Open(conversation)
	if len(live.history) != 0 {
		t.Fatalf("the live agent still holds %d messages", len(live.history))
	}

	// The next turn is answered from nothing: the provider sees the one new
	// message and no earlier ones.
	if err := ch.Submit(ctx, conversation, "third"); err != nil {
		t.Fatal(err)
	}
	last := fake.Requests[len(fake.Requests)-1]
	for _, m := range last {
		if m.Role != "system" && m.Content != "third" {
			t.Fatalf("the cleared context still reached the provider: %q", m.Content)
		}
	}

	// A fresh agent replays only what came after the cut.
	cold := opts.Options
	cold.Conversation = conversation
	fresh, err := New(cold)
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.history) != 2 {
		t.Fatalf("reload replays %d messages, want the two after the cut", len(fresh.history))
	}

	// And the record is whole, with the seam in it.
	all, _, err := st.Transcript(conversation, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var seams, turns int
	for _, m := range all {
		if m.Role == person.RoleCleared {
			seams++
		} else {
			turns++
		}
	}
	if turns != 6 || seams != 1 {
		t.Fatalf("transcript has %d turns and %d seams, want 6 and 1", turns, seams)
	}
	if all[4].Role != person.RoleCleared {
		t.Fatalf("the seam is not where the cut fell: %+v", all)
	}
}

// A chat with nothing in it clears nothing, and says so as a success.
func TestClearOnAnEmptyChatDoesNothing(t *testing.T) {
	a := &Agent{client: &llmtest.Fake{}, bus: bus.New()}
	res, err := a.Clear(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Cleared != 0 || res.Reason != "" {
		t.Fatalf("an empty chat reported %+v", res)
	}
}

// The measure follows the conversation: it is there before the first turn,
// goes out ahead of each turn's end, and drops when the context is condensed.
func TestTheMeterFollowsTheContext(t *testing.T) {
	b := bus.New()
	events, cancel := b.Subscribe(0)
	defer cancel()
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: body(400)}}}
	a, err := New(Options{Client: fake, Bus: b, Conversation: "c", ContextWindow: 32000, MaxTokens: 2000, MaxTurns: 4})
	if err != nil {
		t.Fatal(err)
	}
	start := a.Meter()
	if start.Window != 32000 || start.Limit != InputBudget(32000, 2000) {
		t.Fatalf("meter before any turn = %+v", start)
	}
	if _, err := a.Once(context.Background(), body(400)); err != nil {
		t.Fatal(err)
	}
	after := a.Meter()
	if after.Used <= start.Used {
		t.Fatalf("a turn did not move the meter: %+v then %+v", start, after)
	}
	kinds, _ := drain(events)
	at := func(kind string) int {
		for i, k := range kinds {
			if k == kind {
				return i
			}
		}
		return -1
	}
	if c, d := at(bus.KindContext), at(bus.KindTurnDone); c < 0 || c > d {
		t.Errorf("the turn ended without first saying how full the context is: %v", kinds)
	}

	off, err := New(Options{Client: fake, Conversation: "d", MaxTurns: 4})
	if err != nil {
		t.Fatal(err)
	}
	if m := off.Meter(); m.Limit != 0 || m.Window != 0 {
		t.Errorf("with no window configured the meter claims one: %+v", m)
	}
}

// A box may condense earlier than the window forces it to, and never later.
func TestCompactAtBringsTheLevelDown(t *testing.T) {
	late := InputBudget(100000, 4000)
	if got := Budget(100000, 4000, 0); got != late {
		t.Errorf("unset, the level moved: %d, want %d", got, late)
	}
	if got := Budget(100000, 4000, 40); got != 40000 {
		t.Errorf("at 40%% of 100000 the level is %d", got)
	}
	if got := Budget(100000, 4000, 95); got != late {
		t.Errorf("a level past what fits was honoured: %d, want %d", got, late)
	}
	if got := Budget(0, 4000, 40); got != 0 {
		t.Errorf("with no window there is a level: %d", got)
	}
	// One tool result is held to an eighth of the level: half as many
	// bytes as the level has tokens.
	if got := ResultBudget(100000, 40000); got != 20000 {
		t.Errorf("a result's share at the early level = %d bytes", got)
	}
	if got := ResultBudget(50000, 45000); got != 22500 {
		t.Errorf("a result's share at a late level = %d bytes", got)
	}
	// A large window does not make for a result that takes minutes to read.
	if got := ResultBudget(1_000_000, 400_000); got != maxResult {
		t.Errorf("a result's share of a large window = %d bytes, want %d", got, maxResult)
	}
	// With no level to go by, it falls back to a share of the window.
	if got := ResultBudget(1000, 0); got != 750 {
		t.Errorf("a result's share with no level = %d bytes", got)
	}

	// And the level is where condensing happens.
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "## Active task\nnothing much"}}}
	a := &Agent{client: fake, contextWindow: 100000, maxTokens: 4000, compactAt: 10, bus: bus.New()}
	for i := 0; i < 40; i++ {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: body(200)},
			llm.Message{Role: "assistant", Content: body(200)})
	}
	a.histIDs = make([]int64, len(a.history))
	if a.used() < 10000 || a.used() > late {
		t.Fatalf("the test's conversation is %d tokens, outside the range it is about", a.used())
	}
	before := len(a.history)
	a.maybeCompact(context.Background())
	if len(a.history) >= before {
		t.Error("a conversation past the chosen level was not condensed")
	}
}

// What is to be summarised is cut to what the model reads at once. A
// conversation moved to a model with a smaller window holds more behind the
// cut than that model takes, and a request it refused would be made again at
// the top of every turn.
func TestTheSummaryRequestFitsTheWindow(t *testing.T) {
	const window = 4096
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "## Active task\nMigrating the schema."}}}
	a := &Agent{client: fake, contextWindow: window, maxTokens: 512, bus: bus.New()}
	for i := range 60 {
		a.history = append(a.history,
			llm.Message{Role: "user", Content: fmt.Sprintf("question %d %s", i, body(300))},
			llm.Message{Role: "assistant", Content: body(300)})
	}
	a.history = append(a.history, llm.Message{Role: "user", Content: "the live request"})
	a.histIDs = make([]int64, len(a.history))
	if whole := llm.Estimate(a.history); whole < 2*window {
		t.Fatalf("the conversation is %d tokens, which does not overfill a window of %d", whole, window)
	}

	a.maybeCompact(context.Background())

	if len(fake.Requests) != 1 {
		t.Fatalf("%d requests were made, want the one that summarises", len(fake.Requests))
	}
	sent := fake.Requests[0]
	if got := llm.Estimate(sent); got > window {
		t.Errorf("the summary was asked for with %d tokens, more than the window of %d", got, window)
	}
	asked := sent[len(sent)-1].Content
	if !strings.Contains(asked, "earlier messages are not shown") {
		t.Error("the summariser is not told that the oldest part was left out")
	}
	if !strings.Contains(asked, "question ") || strings.Contains(asked, "question 0 ") {
		t.Error("what was left out is not the oldest part")
	}
}
