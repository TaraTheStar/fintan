// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// testStore opens one person's store in a directory of its own.
func testStore(t *testing.T) *person.Store {
	t.Helper()
	st, err := person.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// testPersona adds a persona and returns its id.
func testPersona(t *testing.T, st *person.Store, name string) string {
	t.Helper()
	p, err := st.CreatePersona(name, "a character for "+name)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// testConversation opens a conversation under a persona and returns its id.
// A conversation has to exist before anything can be appended to it: the
// store refuses a message for an id it does not know.
func testConversation(t *testing.T, st *person.Store, persona string) string {
	t.Helper()
	c, err := st.NewConversation(persona)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func testAgent(t *testing.T, fake *llmtest.Fake, maxTurns int) (*Agent, *person.Store, *bank.Set, *bus.Bus) {
	t.Helper()
	st := testStore(t)
	persona := testPersona(t, st, "scribe")
	reg := tools.NewRegistry()
	reg.Register(tools.RememberTool{})
	reg.Register(tools.RecallTool{})
	b := bus.New()
	banks := testBanks(t)
	a, err := New(Options{
		Client:       fake,
		Registry:     reg,
		Store:        st,
		Bus:          b,
		ToolCtx:      &tools.Context{Banks: banks},
		MaxTurns:     maxTurns,
		Conversation: testConversation(t, st, persona),
		Persona:      persona,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a, st, banks, b
}

// testBanks returns a one-bank set — the ordinary bound-conversation shape.
func testBanks(t *testing.T) *bank.Set {
	t.Helper()
	reg := bank.NewRegistry(filepath.Join(t.TempDir(), "banks"))
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set(nil, "main")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// An agent tags every event it publishes with its own conversation, so a
// page showing one chat can keep another chat's stream out. This is the
// tagging half of that guarantee; the filtering half lives with the
// subscriber. The failure it guards: an untagged event ("") belongs to no
// single chat and would be rendered in every one, and a mis-tagged one would
// land in the wrong chat.
func TestAgentTagsEventsWithItsConversation(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Word received."}}}
	a, _, _, b := testAgent(t, fake, 0)
	events, cancel := b.Subscribe(0)
	defer cancel()

	if err := a.Submit(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}

	// Collect every event's tag. (Negative control: swap a.bus.PublishFor for
	// a.bus.Publish in agent.publish and every event comes back tagged "",
	// so the count for this conversation drops to zero.)
	tags := map[string]int{}
drain:
	for {
		select {
		case ev := <-events:
			tags[ev.Conversation]++
		default:
			break drain
		}
	}
	if tags[a.conversation] == 0 {
		t.Fatalf("no events tagged with the agent's conversation; tags = %v", tags)
	}
	delete(tags, a.conversation)
	if len(tags) != 0 {
		t.Errorf("events published with a foreign or empty tag: %v", tags)
	}
}

func TestTextOnlyTurn(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Word received."}}}
	a, st, _, b := testAgent(t, fake, 0)
	events, cancel := b.Subscribe(0)
	defer cancel()

	if err := a.Submit(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := st.Messages(a.conversation)
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[1].Content != "Word received." {
		t.Fatalf("persisted = %+v", msgs)
	}
	// System prompt goes to the provider but is never persisted.
	if got := fake.Requests[0][0].Role; got != "system" {
		t.Errorf("first wire message role = %q, want system", got)
	}
	kinds := drainKinds(events)
	if !kinds[bus.KindAssistantDone] || !kinds[bus.KindTurnDone] {
		t.Errorf("missing events: %v", kinds)
	}
}

// With no system prompt handed in, the conduct every persona shares is what
// the model is given. A conversation with no prompt at all would have no
// account of what it may do with its tools.
func TestSystemPromptDefaultsToConduct(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Word received."}}}
	a, _, _, _ := testAgent(t, fake, 0)
	if err := a.Submit(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if got := fake.Requests[0][0].Content; got != Conduct || got == "" {
		t.Errorf("system prompt is not the conduct prompt: %.80q", got)
	}
}

func TestToolCallRound(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: []llm.ToolCall{llmtest.Call("c1", "remember", `{"title":"user prefers dark themes"}`)}},
		{Text: "Noted."},
	}}
	a, st, banks, b := testAgent(t, fake, 0)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "remember that I prefer dark themes"); err != nil {
		t.Fatal(err)
	}
	// The end of the turn says what it amounted to, for a page that did not
	// watch all of it.
	_, data := drain(events)
	if done := data[bus.KindTurnDone]; len(done) != 1 || !strings.Contains(done[0], `"tools":1`) || !strings.Contains(done[0], `"ms":`) {
		t.Errorf("turn_done = %v", done)
	}
	// The tool actually ran: a record exists.
	found, err := banks.Recall("dark themes", 5)
	if err != nil || len(found) != 1 {
		t.Fatalf("record not added: %v err=%v", found, err)
	}
	// Wire round 2 carries the tool result back.
	last := fake.Requests[1]
	sawTool := false
	for _, m := range last {
		if m.Role == "tool" && m.ToolCallID == "c1" {
			sawTool = true
		}
	}
	if !sawTool {
		t.Error("tool message missing from second request")
	}
	// History round-trips through the store.
	reloaded, err := New(Options{Client: fake, Registry: tools.NewRegistry(), Store: st, Conversation: a.conversation})
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.history) != 4 {
		t.Errorf("reloaded history = %d messages, want 4", len(reloaded.history))
	}
}

// A model that calls tools forever hits the cap, and the turn is wound up
// with one call that offers no tools: the person hears where it got to, not
// an error, and any call written anyway is not kept.
func TestMaxTurnsCapWindsUp(t *testing.T) {
	loop := llmtest.Turn{ToolCalls: []llm.ToolCall{llmtest.Call("x", "recall", `{"query":"q"}`)}}
	windUp := llmtest.Turn{Text: "Read three of five files; say go on.",
		ToolCalls: []llm.ToolCall{llmtest.Call("y", "recall", `{"query":"q"}`)}}
	fake := &llmtest.Fake{Turns: []llmtest.Turn{loop, loop, loop, windUp, loop}}
	a, st, _, b := testAgent(t, fake, 3)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "go"); !errors.Is(err, ErrOutOfRounds) {
		t.Fatalf("err = %v", err)
	}
	if len(fake.Requests) != 4 {
		t.Fatalf("made %d requests, want 3 rounds and a wind-up", len(fake.Requests))
	}
	if offered := fake.Offered[3]; len(offered) != 0 {
		t.Errorf("the wind-up was offered tools: %v", offered)
	}
	if last := fake.Requests[3][len(fake.Requests[3])-1]; last.Role != "system" || last.Content != windUpNote {
		t.Errorf("the wind-up was not told why: %+v", last)
	}
	msgs, _ := st.Messages(a.conversation)
	if last := msgs[len(msgs)-1]; last.Role != "assistant" || last.Content != windUp.Text || len(last.ToolCalls) != 0 {
		t.Errorf("the last message = %+v", last)
	}
	_, data := drain(events)
	if len(data[bus.KindStopped]) != 1 || !strings.Contains(data[bus.KindStopped][0], "rounds") {
		t.Errorf("stopped events = %v", data[bus.KindStopped])
	}
	if len(data[bus.KindError]) != 0 {
		t.Errorf("a wound-up turn reported an error: %v", data[bus.KindError])
	}
	if done := data[bus.KindTurnDone]; len(done) != 1 || strings.Contains(done[0], "ms") {
		t.Errorf("turn_done = %v", done)
	}
}

func TestUnknownToolBecomesToolMessage(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: []llm.ToolCall{llmtest.Call("c1", "summon_demon", `{}`)}},
		{Text: "My mistake."},
	}}
	a, st, _, _ := testAgent(t, fake, 0)
	if err := a.Submit(context.Background(), "do a thing"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := st.Messages(a.conversation)
	var toolMsg *person.Message
	for i := range msgs {
		if msgs[i].Role == "tool" {
			toolMsg = &msgs[i]
		}
	}
	if toolMsg == nil || toolMsg.Name != "summon_demon" {
		t.Fatalf("no tool message persisted: %+v", msgs)
	}
}

// A finished conversation is read-only, and a turn sent to one must stop at
// the door: the message is refused before anything is published or asked of
// the model. The agent here was built while the conversation was still open,
// which is the case Live cannot catch — the refusal has to be the
// store's, at the moment of the write.
func TestTurnToAnEndedConversationDoesNothing(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "should never be said"}}}
	a, st, _, b := testAgent(t, fake, 0)
	if err := st.EndConversation(a.conversation); err != nil {
		t.Fatal(err)
	}
	events, cancel := b.Subscribe(0)
	defer cancel()

	reply, err := a.Once(context.Background(), "one more thing")
	if !errors.Is(err, person.ErrEnded) {
		t.Fatalf("err = %v, want person.ErrEnded", err)
	}
	if reply != "" {
		t.Errorf("a refused turn returned a reply: %q", reply)
	}
	if len(fake.Requests) != 0 {
		t.Errorf("the model was called %d time(s) for a finished conversation", len(fake.Requests))
	}
	msgs, err := st.Messages(a.conversation)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Errorf("the finished conversation gained %d message(s): %+v", len(msgs), msgs)
	}
	// Nor is the refused message kept in memory, where a later turn would
	// replay words the transcript does not hold.
	if len(a.history) != 0 || len(a.histIDs) != 0 {
		t.Errorf("the refused message stayed in history: %d messages, %d ids", len(a.history), len(a.histIDs))
	}
	// Whoever is watching is told why and that the turn is over, and is not
	// shown the message as though it had been taken.
	kinds := drainKinds(events)
	if !kinds[bus.KindError] || !kinds[bus.KindTurnDone] {
		t.Errorf("the refusal was not announced: %v", kinds)
	}
	if kinds[bus.KindUserMessage] {
		t.Error("a refused message was published as though it had been accepted")
	}
}

// endingTool finishes its own conversation when it is run: the person pressing
// "end" while a tool round is in flight.
type endingTool struct {
	end func() error
}

func (endingTool) Name() string               { return "slow_lookup" }
func (endingTool) Description() string        { return "A lookup that takes long enough to be interrupted." }
func (endingTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (e endingTool) Run(context.Context, map[string]any, *tools.Context) (tools.Result, error) {
	if err := e.end(); err != nil {
		return tools.Result{}, err
	}
	return tools.Result{LLMOutput: "found it"}, nil
}

// A conversation ended while a turn is running stops that turn. Carrying on in
// memory would be answering into something its person has closed, and the
// reply would exist nowhere but on the bus.
func TestConversationEndedMidTurnStopsTheTurn(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: []llm.ToolCall{llmtest.Call("c1", "slow_lookup", `{}`)}},
		{Text: "said after the end"},
	}}
	st := testStore(t)
	persona := testPersona(t, st, "scribe")
	conversation := testConversation(t, st, persona)
	reg := tools.NewRegistry()
	reg.Register(endingTool{end: func() error { return st.EndConversation(conversation) }})
	b := bus.New()
	a, err := New(Options{
		Client:       fake,
		Registry:     reg,
		Store:        st,
		Bus:          b,
		ToolCtx:      &tools.Context{},
		Conversation: conversation,
		Persona:      persona,
	})
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := b.Subscribe(0)
	defer cancel()

	if _, err := a.Once(context.Background(), "look this up"); !errors.Is(err, person.ErrEnded) {
		t.Fatalf("err = %v, want person.ErrEnded", err)
	}
	// The model was asked once, before the end, and not again after it.
	if len(fake.Requests) != 1 {
		t.Errorf("made %d model requests, want 1 — the turn carried on past the end", len(fake.Requests))
	}
	// What was written before the end stays; nothing was written after it.
	msgs, err := st.Messages(conversation)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[1].Role != "assistant" || len(msgs[1].ToolCalls) == 0 {
		t.Fatalf("transcript = %+v, want the message and the tool request made before the end", msgs)
	}
	for _, m := range msgs {
		if m.Content == "said after the end" || m.Role == "tool" {
			t.Errorf("a message was persisted after the conversation ended: %+v", m)
		}
	}
	kinds := drainKinds(events)
	if !kinds[bus.KindError] || !kinds[bus.KindTurnDone] {
		t.Errorf("the stopped turn was not closed on the bus: %v", kinds)
	}
	if kinds[bus.KindAssistantDone] {
		t.Error("a reply was published for a turn that was stopped")
	}
}

// The argument a tool card shows is the one that names what the call is
// about, most specific first, and raw JSON only when none of them is present.
func TestSummarizeArgsPicksTheMostSpecificTarget(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"body":"b","title":"t","query":"q","url":"https://example.com/a"}`, "https://example.com/a"},
		{`{"body":"b","title":"t","query":"q"}`, "q"},
		{`{"body":"b","title":"t"}`, "t"},
		{`{"body":"b"}`, "b"},
		{`{"limit":5}`, `{"limit":5}`},
		{`not json`, `not json`},
	} {
		if got := summarizeArgs(c.in); got != c.want {
			t.Errorf("summarizeArgs(%s) = %q, want %q", c.in, got, c.want)
		}
	}
}

func drainKinds(ch <-chan bus.Event) map[string]bool {
	kinds := map[string]bool{}
	for {
		select {
		case ev := <-ch:
			kinds[ev.Kind] = true
		default:
			return kinds
		}
	}
}

// A tool result larger than the model's window is cut before it is stored.
// Stored whole, it would overflow the next call, and compaction keeps the
// newest messages intact, so every retry would fail the same way.
func TestToolResultIsCutToAShareOfTheWindow(t *testing.T) {
	a := &Agent{contextWindow: 1000, roundLeft: 1500}
	out := a.fit(strings.Repeat("x", 5000))
	if !strings.HasPrefix(out, strings.Repeat("x", 750)+"\n\n[cut here: 750 of 5000 bytes shown") {
		t.Errorf("result not cut at three quarters of the window: %d bytes, tail %q", len(out), out[len(out)-60:])
	}
	if got := a.fit("short"); got != "short" {
		t.Errorf("a short result was changed: %q", got)
	}
	if got := (&Agent{}).fit(strings.Repeat("x", 5000)); len(got) != 5000 {
		t.Errorf("with no window configured the result was cut to %d bytes", len(got))
	}
}

// The results of one round share twice what one may hold. A model that asks
// for many pages at once would otherwise fill its window in a single round,
// which condensing cannot undo, since it leaves the newest rounds whole.
func TestOneRoundsResultsShareWhatARoundMayHold(t *testing.T) {
	const window = 100_000
	one := ResultBudget(window, 0)
	a := &Agent{contextWindow: window, roundLeft: 2 * one}
	kept := 0
	for range 10 {
		out := a.fit(strings.Repeat("x", 2*one))
		if strings.HasPrefix(out, "x") {
			kept += strings.Count(out, "x")
		} else if !strings.Contains(out, "Ask for this one again") {
			t.Fatalf("a result past the round's share reads %q", out)
		}
	}
	if kept != 2*one {
		t.Errorf("ten results at once kept %d bytes between them, want the round's %d", kept, 2*one)
	}
	// A short result still fits beside a full round and is not replaced by
	// a note longer than itself.
	if got := a.fit(""); got != "" {
		t.Errorf("an empty result became %q", got)
	}
	// The next round starts with its own share.
	a.roundLeft = 2 * one
	if out := a.fit(strings.Repeat("x", 10)); out != strings.Repeat("x", 10) {
		t.Errorf("the next round's first result was cut: %q", out)
	}
}

// A turn that was stopped between the model's reply and its tools does not
// run them: remember and remind never look at their context, and would
// otherwise write after their person ended the conversation.
func TestStoppedTurnRunsNoTools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: []llm.ToolCall{llmtest.Call("c1", "remember", `{"title":"written after the stop"}`)}},
		{Text: "never reached"},
	}}
	a, st, banks, _ := testAgent(t, fake, 0)
	// The scripted model answers whatever its context says, so a context
	// cancelled from the start stands for a stop that lands just after the
	// reply carrying the tool call.
	cancel()
	_ = a.Submit(ctx, "remember this")
	if found, _ := banks.Recall("written after the stop", 5); len(found) != 0 {
		t.Errorf("a tool ran after the turn was stopped: %v", found)
	}
	// The call it never made is still answered. A model server that
	// matches calls to results would otherwise refuse the conversation
	// from here on.
	msgs, err := st.Messages(a.conversation)
	if err != nil {
		t.Fatal(err)
	}
	asked, answered := 0, 0
	for _, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			asked++
		}
		if m.Role == "tool" && m.ToolCallID == "c1" && strings.HasPrefix(m.Content, "not run") {
			answered++
		}
	}
	if asked != 1 || answered != 1 {
		t.Errorf("%d messages with calls kept and %d answered as not run, want one of each: %+v", asked, answered, msgs)
	}
}

// drain returns the kinds of every event published so far, with their data.
func drain(events <-chan bus.Event) (kinds []string, data map[string][]string) {
	data = map[string][]string{}
	for {
		select {
		case ev := <-events:
			kinds = append(kinds, ev.Kind)
			data[ev.Kind] = append(data[ev.Kind], string(ev.Data))
		default:
			return kinds, data
		}
	}
}

// The model's thinking reaches whoever is watching and goes nowhere else:
// not into the conversation, and not back to the model.
func TestThinkingIsShownAndNotKept(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{Reasoning: "They asked about tea. I should answer plainly.", Text: "Oolong."},
		{Text: "Still oolong."},
	}}
	a, st, _, b := testAgent(t, fake, 0)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "which tea?"); err != nil {
		t.Fatal(err)
	}
	_, data := drain(events)
	if got := data[bus.KindReasoningDelta]; len(got) != 1 || !strings.Contains(got[0], "answer plainly") {
		t.Fatalf("thinking events = %v", got)
	}
	msgs, _ := st.Messages(a.conversation)
	for _, m := range msgs {
		if strings.Contains(m.Content, "answer plainly") {
			t.Errorf("thinking was stored in the conversation: %+v", m)
		}
	}
	if err := a.Submit(context.Background(), "sure?"); err != nil {
		t.Fatal(err)
	}
	for _, m := range fake.Requests[1] {
		if strings.Contains(m.Content, "answer plainly") {
			t.Errorf("thinking was sent back to the model: %+v", m)
		}
	}
}

// halting streams some text and then waits to be stopped, as a model does
// that is still writing when its person has read enough.
type halting struct{ started chan struct{} }

func (h halting) Chat(ctx context.Context, _ llm.ChatRequest) (<-chan llm.Event, error) {
	ch := make(chan llm.Event, 2)
	go func() {
		defer close(ch)
		ch <- llm.Event{Type: llm.EventTextDelta, Text: "The first half of an answer"}
		close(h.started)
		<-ctx.Done()
		ch <- llm.Event{Type: llm.EventError, Error: ctx.Err()}
	}()
	return ch, nil
}

// A turn its person stops keeps what was written, says it was stopped and
// not that something broke, and leaves the conversation usable.
func TestAStoppedTurnKeepsWhatWasWritten(t *testing.T) {
	st := testStore(t)
	persona := testPersona(t, st, "scribe")
	b := bus.New()
	model := halting{started: make(chan struct{})}
	a, err := New(Options{Client: model, Store: st, Bus: b, Conversation: testConversation(t, st, persona), Persona: persona})
	if err != nil {
		t.Fatal(err)
	}
	events, cancelSub := b.Subscribe(0)
	defer cancelSub()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Submit(ctx, "tell me everything") }()
	<-model.started
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped turn returned %v", err)
	}
	kinds, data := drain(events)
	if len(data[bus.KindStopped]) != 1 || !strings.Contains(data[bus.KindStopped][0], "person") {
		t.Errorf("stopped events = %v", data[bus.KindStopped])
	}
	if len(data[bus.KindError]) != 0 {
		t.Errorf("a stop was reported as an error: %v", data[bus.KindError])
	}
	if kinds[len(kinds)-1] != bus.KindTurnDone {
		t.Errorf("the turn was not closed: %v", kinds)
	}
	msgs, _ := st.Messages(a.conversation)
	if last := msgs[len(msgs)-1]; last.Role != "assistant" || last.Content != "The first half of an answer" {
		t.Errorf("the partial answer was not kept: %+v", last)
	}
}

// A model going round in circles is cut off by the client. What it had said
// is kept, what it asked to do in that state is not done, and the turn ends.
func TestARepeatingModelIsStoppedAndRunsNoTools(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{Text: "and again and again and again", Finish: llm.FinishRepetition,
			ToolCalls: []llm.ToolCall{llmtest.Call("c1", "remember", `{"title":"written while looping"}`)}},
		{Text: "never reached"},
	}}
	a, st, banks, b := testAgent(t, fake, 0)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "go on"); !errors.Is(err, ErrRepeating) {
		t.Fatalf("err = %v", err)
	}
	if found, _ := banks.Recall("written while looping", 5); len(found) != 0 {
		t.Errorf("a tool ran for a model that was looping: %v", found)
	}
	_, data := drain(events)
	if len(data[bus.KindStopped]) != 1 || !strings.Contains(data[bus.KindStopped][0], "repeating") {
		t.Errorf("stopped events = %v", data[bus.KindStopped])
	}
	// A turn that was cut short does not claim to have finished.
	if done := data[bus.KindTurnDone]; len(done) != 1 || strings.Contains(done[0], "ms") {
		t.Errorf("turn_done = %v", done)
	}
	if len(fake.Requests) != 1 {
		t.Errorf("the model was called %d times, want once", len(fake.Requests))
	}
	msgs, _ := st.Messages(a.conversation)
	if last := msgs[len(msgs)-1]; last.Role != "assistant" || len(last.ToolCalls) != 0 {
		t.Errorf("the last message = %+v", last)
	}
}

// A model server that never answered ends the turn with words a person can
// act on, not the client's, and the turn is closed.
func TestAModelServerThatNeverAnsweredIsSaidPlainly(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Err: &llm.FirstTokenTimeoutError{Wait: 10 * time.Minute}}}}
	a, _, _, b := testAgent(t, fake, 5)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "hello"); !errors.Is(err, llm.ErrFirstTokenTimeout) {
		t.Fatalf("Submit = %v", err)
	}
	kinds, data := drain(events)
	if len(data[bus.KindError]) != 1 || !strings.Contains(data[bus.KindError][0], "sent nothing back in 10 minutes") ||
		!strings.Contains(data[bus.KindError][0], "check the model server") {
		t.Errorf("error events = %v", data[bus.KindError])
	}
	if kinds[len(kinds)-1] != bus.KindTurnDone {
		t.Errorf("the turn was not closed: %v", kinds)
	}
}

// Each call to the model says where its time went, and says it with no
// words of the conversation in it.
func TestEachModelCallSaysWhereItsTimeWent(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "a secret answer", Timings: &llm.Timings{
		FirstChunk: 1500 * time.Millisecond, Elapsed: 4 * time.Second, Reported: true,
		PromptTokens: 120, CachedTokens: 900, PromptTime: 1200 * time.Millisecond, OutputTokens: 80, OutputTime: 2 * time.Second,
	}}}}
	a, _, _, b := testAgent(t, fake, 5)
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "a secret question"); err != nil {
		t.Fatal(err)
	}
	_, data := drain(events)
	if len(data[bus.KindTimings]) != 1 {
		t.Fatalf("timings events = %v", data[bus.KindTimings])
	}
	got := data[bus.KindTimings][0]
	for _, want := range []string{`"first_ms":1500`, `"total_ms":4000`, `"reported":true`, `"read":120`, `"reused":900`, `"read_ms":1200`, `"wrote":80`, `"wrote_ms":2000`} {
		if !strings.Contains(got, want) {
			t.Errorf("timings %s lack %s", got, want)
		}
	}
	if strings.Contains(got, "secret") {
		t.Errorf("timings carry words: %s", got)
	}
}
