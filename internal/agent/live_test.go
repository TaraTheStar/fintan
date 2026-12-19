// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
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

// testLive builds a Live over a fresh store with no Binder: every
// conversation gets the conduct prompt and no memory.
func testLive(t *testing.T, fake *llmtest.Fake) (*Live, *person.Store) {
	t.Helper()
	st := testStore(t)
	ch := NewLive(LiveOptions{
		Options: Options{
			Client:   fake,
			Registry: tools.NewRegistry(),
			Store:    st,
			Bus:      bus.New(),
			ToolCtx:  &tools.Context{},
		},
	})
	return ch, st
}

// A submit to a conversation persists to that conversation and no other. This
// is the routing everything multi-conversation rests on: get it wrong and
// every conversation writes into one transcript.
func TestChamberRoutesSubmitToItsOwnConversation(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "reply to other"}}}
	ch, st := testLive(t, fake)
	persona := testPersona(t, st, "scribe")
	first := testConversation(t, st, persona)
	other := testConversation(t, st, persona)

	// Open the first so there is a live Agent the turn could wrongly reach.
	if _, err := ch.Open(first); err != nil {
		t.Fatal(err)
	}
	if err := ch.Submit(context.Background(), other, "hello other"); err != nil {
		t.Fatal(err)
	}

	// The turn landed under the conversation it was sent to. (Negative
	// control: stop Open from overriding o.Conversation and it lands under
	// the template's id instead.)
	got, _ := st.Messages(other)
	if len(got) != 2 || got[0].Content != "hello other" || got[1].Content != "reply to other" {
		t.Fatalf("the addressed transcript = %+v, want the submitted turn", got)
	}
	// And the one opened but never addressed stays empty, so nothing leaked
	// into it.
	if untouched, _ := st.Messages(first); len(untouched) != 0 {
		t.Errorf("another conversation got %d messages, want 0 — the turn leaked into it", len(untouched))
	}
}

// LiveIDs reports exactly the conversations open in Live — none to
// start, then each id opened on demand. It must track Open, not the store: a
// conversation that exists but was never addressed has no Agent.
func TestChamberLiveIDs(t *testing.T) {
	ch, st := testLive(t, &llmtest.Fake{})
	persona := testPersona(t, st, "scribe")
	cold := testConversation(t, st, persona)
	warm := testConversation(t, st, persona)

	// A new Live holds nothing: no conversation is opened for it.
	if ids := ch.LiveIDs(); len(ids) != 0 {
		t.Errorf("live set = %v, want empty before anything is opened", ids)
	}

	// Opening one adds it. (Negative control: have LiveIDs read from a fixed map
	// rather than c.live and this stays absent.)
	if _, err := ch.Open(warm); err != nil {
		t.Fatal(err)
	}
	ids := ch.LiveIDs()
	if !ids[warm] {
		t.Error("an opened conversation is not in the live set")
	}
	// A conversation only in the store — never opened — is NOT live.
	if ids[cold] {
		t.Error("a never-opened conversation appeared in the live set")
	}

	// The returned map is a copy — mutating it cannot corrupt Live.
	ch.LiveIDs()["injected"] = true
	if ch.LiveIDs()["injected"] {
		t.Error("LiveIDs handed out a reference to the live map")
	}
}

// Open is per-conversation: one Agent per id, and an id the store does not
// know is refused rather than brought into being.
func TestChamberOpenIsPerConversation(t *testing.T) {
	ch, st := testLive(t, &llmtest.Fake{})
	persona := testPersona(t, st, "scribe")
	x := testConversation(t, st, persona)
	y := testConversation(t, st, persona)

	x1, err := ch.Open(x)
	if err != nil {
		t.Fatal(err)
	}
	x2, _ := ch.Open(x)
	if x1 != x2 {
		t.Error("Open built two agents for one conversation")
	}
	ya, _ := ch.Open(y)
	if x1 == ya {
		t.Error("two conversations share one agent")
	}

	// A conversation is created by its person, with a persona named. Opening
	// one by id alone must not create it: there would be no persona to bind.
	for _, id := range []string{"", "nonesuch"} {
		if _, err := ch.Open(id); !errors.Is(err, person.ErrNotFound) {
			t.Errorf("Open(%q) = %v, want person.ErrNotFound", id, err)
		}
		if ch.LiveIDs()[id] {
			t.Errorf("a refused Open(%q) left an agent behind", id)
		}
	}
}

// With no Binder, a conversation gets the conduct prompt alone and no memory.
// That is the default-deny state, and it has to be reachable without an error:
// the memory tools then report having none rather than reaching a bank nothing
// bound.
func TestChamberWithoutABinderIsDefaultDeny(t *testing.T) {
	ch, st := testLive(t, &llmtest.Fake{})
	a, err := ch.Open(testConversation(t, st, testPersona(t, st, "scribe")))
	if err != nil {
		t.Fatal(err)
	}
	if a.system != Conduct {
		t.Errorf("unbound conversation's prompt is not the conduct prompt: %.80q", a.system)
	}
	if a.toolCtx.Banks.CanRead() || a.toolCtx.Banks.CanWrite() {
		t.Error("a conversation nothing bound can reach memory")
	}
}

// memoryBinder binds each persona to the memory its person's store gives it.
func memoryBinder(st *person.Store) Binder {
	return func(persona string) (Binding, error) {
		banks, err := st.Memory(persona)
		return Binding{System: "You are " + persona + ".", Banks: banks}, err
	}
}

// Two conversations under different personas get different memory, and
// neither can reach the other's. Live is where a conversation acquires
// its bank set, and the failure this guards against is every conversation
// sharing one tool context, and so one memory.
func TestChamberBindsEachChatToItsOwnBanks(t *testing.T) {
	st := testStore(t)
	work, home := testPersona(t, st, "work"), testPersona(t, st, "home")
	workChat, homeChat := testConversation(t, st, work), testConversation(t, st, home)

	// The work persona remembers something; the home persona then looks for it.
	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: []llm.ToolCall{llmtest.Call("c1", "remember", `{"title":"the vault code is kept offsite"}`)}},
		{Text: "Kept."},
		{ToolCalls: []llm.ToolCall{llmtest.Call("c2", "recall", `{"query":"vault code"}`)}},
		{Text: "Nothing on file."},
	}}
	reg := tools.NewRegistry()
	reg.Register(tools.RememberTool{})
	reg.Register(tools.RecallTool{})
	ch := NewLive(LiveOptions{
		Options: Options{
			Client:   fake,
			Registry: reg,
			Store:    st,
			Bus:      bus.New(),
			ToolCtx:  &tools.Context{},
		},
		Bind: memoryBinder(st),
	})
	ctx := context.Background()
	if err := ch.Submit(ctx, workChat, "remember where the vault code is"); err != nil {
		t.Fatal(err)
	}
	if err := ch.Submit(ctx, homeChat, "where is the vault code?"); err != nil {
		t.Fatal(err)
	}

	workAgent, err := ch.Open(workChat)
	if err != nil {
		t.Fatal(err)
	}
	homeAgent, err := ch.Open(homeChat)
	if err != nil {
		t.Fatal(err)
	}
	if workAgent.toolCtx == homeAgent.toolCtx {
		t.Fatal("two conversations share one tool context")
	}
	if workAgent.toolCtx.Banks == homeAgent.toolCtx.Banks {
		t.Fatal("two personas share one bank set")
	}
	if got, want := workAgent.toolCtx.Banks.Writable(), person.PersonaBank(work); got != want {
		t.Errorf("work conversation writes to %q, want %q", got, want)
	}
	if got, want := homeAgent.toolCtx.Banks.Writable(), person.PersonaBank(home); got != want {
		t.Errorf("home conversation writes to %q, want %q", got, want)
	}

	// The record is where the work persona can find it, stamped with the
	// conversation that wrote it.
	kept, err := workAgent.toolCtx.Banks.Recall("vault code", 5)
	if err != nil || len(kept) != 1 {
		t.Fatalf("the remembering persona recalls %d record(s), err=%v; want the one it wrote", len(kept), err)
	}
	if got, want := kept[0].OriginSession, person.Origin(workChat); got != want {
		t.Errorf("record origin = %q, want %q", got, want)
	}
	// And nowhere the home persona can: not through its bank set, and not in
	// what its recall tool handed the model.
	if leaked, err := homeAgent.toolCtx.Banks.Recall("vault code", 5); err != nil || len(leaked) != 0 {
		t.Errorf("another persona recalled %d record(s), err=%v; want none", len(leaked), err)
	}
	var recalled string
	for _, m := range fake.Requests[len(fake.Requests)-1] {
		if m.Role == "tool" && m.ToolCallID == "c2" {
			recalled = m.Content
		}
	}
	if recalled == "" {
		t.Fatal("the recall result never reached the model")
	}
	if strings.Contains(recalled, "vault") {
		t.Errorf("the home persona's recall returned the work persona's memory: %q", recalled)
	}

	// Each conversation's context says where it is, which is what provenance
	// and reminders are stamped from.
	for _, c := range []struct {
		a                     *Agent
		persona, conversation string
	}{{workAgent, work, workChat}, {homeAgent, home, homeChat}} {
		tc := c.a.toolCtx
		if tc.Origin != person.Origin(c.conversation) || tc.Persona != c.persona || tc.Conversation != c.conversation {
			t.Errorf("tool context = {origin %q, persona %q, conversation %q}, want %q / %q / %q",
				tc.Origin, tc.Persona, tc.Conversation, person.Origin(c.conversation), c.persona, c.conversation)
		}
	}
	if tc := ch.opts.ToolCtx; tc.Banks != nil || tc.Origin != "" || tc.Persona != "" {
		t.Error("the shared template acquired a conversation's binding; each conversation must get a copy")
	}
}

// A conversation is answered under the persona its row names. There is no
// argument by which a caller could choose another: re-pointing a conversation
// at different memory mid-history would leave a transcript from a context the
// new binding cannot see — the one behaviour a partition must never have.
func TestChamberAnswersUnderThePersonaTheConversationNames(t *testing.T) {
	st := testStore(t)
	work, home := testPersona(t, st, "work"), testPersona(t, st, "home")
	// Created in this order so "the most recent persona" and "the first
	// persona" are both wrong answers for one of the two.
	homeChat, workChat := testConversation(t, st, home), testConversation(t, st, work)

	var bound []string
	newLive := func(fake *llmtest.Fake) *Live {
		return NewLive(LiveOptions{
			Options: Options{
				Client:   fake,
				Registry: tools.NewRegistry(),
				Store:    st,
				Bus:      bus.New(),
				ToolCtx:  &tools.Context{},
				// A persona on the template is not a default: the row wins.
				Persona: "nonesuch",
			},
			Bind: func(persona string) (Binding, error) {
				bound = append(bound, persona)
				return Binding{System: "You are " + persona + "."}, nil
			},
		})
	}

	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "at home"}, {Text: "at work"}}}
	ch := newLive(fake)
	ctx := context.Background()
	if err := ch.Submit(ctx, homeChat, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := ch.Submit(ctx, workChat, "hello"); err != nil {
		t.Fatal(err)
	}
	if len(bound) != 2 || bound[0] != home || bound[1] != work {
		t.Fatalf("binder was asked for %v, want [%s %s]", bound, home, work)
	}
	// The model was addressed in each persona's own character.
	if got, want := fake.Requests[0][0].Content, "You are "+home+"."; got != want {
		t.Errorf("home conversation's system prompt = %q, want %q", got, want)
	}
	if got, want := fake.Requests[1][0].Content, "You are "+work+"."; got != want {
		t.Errorf("work conversation's system prompt = %q, want %q", got, want)
	}

	// A later start reads the same rows and lands on the same personas.
	again := newLive(&llmtest.Fake{})
	for conversation, want := range map[string]string{homeChat: home, workChat: work} {
		a, err := again.Open(conversation)
		if err != nil {
			t.Fatal(err)
		}
		if a.persona != want {
			t.Errorf("conversation reopened under persona %q, want the %q its row names", a.persona, want)
		}
	}
}

// A binder that cannot resolve a persona refuses the conversation rather than
// opening it with whatever it has: a conversation answered without its
// character and memory is a different conversation.
func TestChamberRefusesAConversationItCannotBind(t *testing.T) {
	st := testStore(t)
	conversation := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{}
	ch := NewLive(LiveOptions{
		Options: Options{Client: fake, Registry: tools.NewRegistry(), Store: st, Bus: bus.New(), ToolCtx: &tools.Context{}},
		Bind:    func(string) (Binding, error) { return Binding{}, errors.New("memory file unreadable") },
	})
	if err := ch.Submit(context.Background(), conversation, "hello"); err == nil {
		t.Fatal("a conversation that could not be bound was answered anyway")
	}
	if len(fake.Requests) != 0 || ch.LiveIDs()[conversation] {
		t.Error("a refused binding still left a live agent or reached the model")
	}
}

// An Agent holds the system prompt it was built with. When a persona's
// character is edited, the conversations open under it are dropped so the
// next message is answered in the character its person just approved — and
// conversations under other personas are left as they are.
func TestChamberForgetPersonaRebuildsWithTheNewCharacter(t *testing.T) {
	st := testStore(t)
	edited, other := testPersona(t, st, "edited"), testPersona(t, st, "other")
	editedChat, otherChat := testConversation(t, st, edited), testConversation(t, st, other)

	// The binder's answer changes every time it is asked, as a character does
	// when it is rewritten.
	calls := map[string]int{}
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "one"}, {Text: "two"}, {Text: "three"}}}
	ch := NewLive(LiveOptions{
		Options: Options{Client: fake, Registry: tools.NewRegistry(), Store: st, Bus: bus.New(), ToolCtx: &tools.Context{}},
		Bind: func(persona string) (Binding, error) {
			calls[persona]++
			return Binding{System: fmt.Sprintf("character of %s, draft %d", persona, calls[persona])}, nil
		},
	})
	ctx := context.Background()
	system := func(i int) string { return fake.Requests[i][0].Content }

	if err := ch.Submit(ctx, editedChat, "first"); err != nil {
		t.Fatal(err)
	}
	// Without a ForgetPersona the live Agent is reused, prompt and all: the
	// binder is not asked again on every message.
	if err := ch.Submit(ctx, editedChat, "second"); err != nil {
		t.Fatal(err)
	}
	if system(0) != system(1) || calls[edited] != 1 {
		t.Fatalf("the prompt changed with nothing forgotten: %q then %q after %d binds", system(0), system(1), calls[edited])
	}
	otherBefore, err := ch.Open(otherChat)
	if err != nil {
		t.Fatal(err)
	}

	ch.ForgetPersona(edited)
	if ch.LiveIDs()[editedChat] {
		t.Fatal("the edited persona's conversation is still live")
	}

	if err := ch.Submit(ctx, editedChat, "third"); err != nil {
		t.Fatal(err)
	}
	if system(2) == system(1) {
		t.Errorf("the next message was answered under the old character: %q", system(2))
	}
	if want := "character of " + edited + ", draft 2"; system(2) != want {
		t.Errorf("system prompt after the edit = %q, want %q", system(2), want)
	}
	// The rebuilt Agent picked the conversation up where it was: the earlier
	// turns are replayed under the new prompt.
	if got := len(fake.Requests[2]); got != 6 {
		t.Errorf("the rebuilt conversation sent %d messages, want the prompt, two earlier turns and the new message", got)
	}
	// The other persona's conversation was not rebuilt.
	otherAfter, err := ch.Open(otherChat)
	if err != nil {
		t.Fatal(err)
	}
	if otherAfter != otherBefore || calls[other] != 1 {
		t.Error("editing one persona rebuilt a conversation under another")
	}
}

// Forget drops one conversation's Agent, and the next Open builds a fresh one
// from the store rather than handing back the one that was dropped.
func TestChamberForgetRebuildsFromTheStore(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "reply"}}}
	ch, st := testLive(t, fake)
	persona := testPersona(t, st, "scribe")
	conversation, sibling := testConversation(t, st, persona), testConversation(t, st, persona)

	if err := ch.Submit(context.Background(), conversation, "hello"); err != nil {
		t.Fatal(err)
	}
	before, _ := ch.Open(conversation)
	kept, _ := ch.Open(sibling)

	ch.Forget(conversation)
	if ch.LiveIDs()[conversation] {
		t.Fatal("a forgotten conversation is still live")
	}
	if !ch.LiveIDs()[sibling] {
		t.Error("forgetting one conversation dropped another")
	}
	after, err := ch.Open(conversation)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Error("Open returned the Agent that was forgotten")
	}
	if len(after.history) != 2 {
		t.Errorf("the rebuilt Agent loaded %d messages, want the stored turn", len(after.history))
	}
	if again, _ := ch.Open(sibling); again != kept {
		t.Error("the sibling conversation was rebuilt")
	}
}

// A finished conversation is refused at the door. No Agent exists to speak for
// it, so Live has to say so on the bus itself: the submit was already
// acknowledged, and a page that heard nothing would wait on a turn that never
// started.
func TestChamberRefusesAnEndedConversation(t *testing.T) {
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "before the end"}, {Text: "should never be said"}}}
	ch, st := testLive(t, fake)
	conversation := testConversation(t, st, testPersona(t, st, "scribe"))
	ctx := context.Background()

	// Live first, so the refusal is not just "never opened".
	if err := ch.Submit(ctx, conversation, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := st.EndConversation(conversation); err != nil {
		t.Fatal(err)
	}

	if _, err := ch.Open(conversation); !errors.Is(err, person.ErrEnded) {
		t.Fatalf("Open on a finished conversation = %v, want person.ErrEnded", err)
	}
	if ch.LiveIDs()[conversation] {
		t.Error("a finished conversation kept its live agent")
	}

	events, cancel := ch.opts.Bus.Subscribe(ch.opts.Bus.SeqHead())
	defer cancel()
	if err := ch.Submit(ctx, conversation, "one more thing"); !errors.Is(err, person.ErrEnded) {
		t.Fatalf("Submit to a finished conversation = %v, want person.ErrEnded", err)
	}
	kinds := map[string]int{}
drain:
	for {
		select {
		case ev := <-events:
			if ev.Conversation != conversation {
				t.Errorf("%s event tagged %q, want the refused conversation", ev.Kind, ev.Conversation)
			}
			kinds[ev.Kind]++
		default:
			break drain
		}
	}
	if kinds[bus.KindError] != 1 || kinds[bus.KindTurnDone] != 1 || len(kinds) != 2 {
		t.Errorf("events after the refusal = %v, want one error and one turn_done", kinds)
	}
	if len(fake.Requests) != 1 {
		t.Errorf("the model was called %d time(s), want only the turn before the end", len(fake.Requests))
	}
	if msgs, _ := st.Messages(conversation); len(msgs) != 2 {
		t.Errorf("the finished conversation holds %d messages, want the two from before the end", len(msgs))
	}
}

// An Agent forgotten in the middle of a turn stays the conversation's Agent
// until the turn is over. Whatever opens the conversation meanwhile sees the
// turn in progress, and the next message is answered by one built from the
// whole of it.
func TestForgettingMidTurnWaitsForTheTurn(t *testing.T) {
	st := testStore(t)
	model := halting{started: make(chan struct{})}
	ch := NewLive(LiveOptions{Options: Options{
		Client: model, Registry: tools.NewRegistry(), Store: st, Bus: bus.New(), ToolCtx: &tools.Context{},
	}})
	persona := testPersona(t, st, "scribe")
	conv := testConversation(t, st, persona)
	before, err := ch.Open(conv)
	if err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ch.Submit(ctx, conv, "go on")
	}()
	<-model.started

	ch.Forget(conv)
	ch.ForgetPersona(persona)
	during, err := ch.Open(conv)
	if err != nil {
		t.Fatal(err)
	}
	if during != before {
		t.Error("the conversation was given a second Agent while the first was still answering")
	}

	stop()
	<-done
	after, err := ch.Open(conv)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Error("the forgotten Agent outlived its turn")
	}
}
