// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func rereading(t *testing.T, st Store, conversation string, fake *llmtest.Fake, window int) *Agent {
	t.Helper()
	reg := tools.NewRegistry()
	reg.Register(tools.RereadTool{})
	a, err := New(Options{Client: fake, Registry: reg, Store: st, ToolCtx: &tools.Context{},
		Conversation: conversation, System: "You are a persona.", ContextWindow: window, MaxTokens: 1024})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func reread(args string) llmtest.Turn {
	return llmtest.Turn{ToolCalls: []llm.ToolCall{llmtest.Call("again", tools.RereadToolName, args)}}
}

func put(t *testing.T, st *person.Store, c string, m person.Message) int64 {
	t.Helper()
	id, err := st.AppendMessage(c, m)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// ranBuild stores a call and its long result, and returns the result's number.
func ranBuild(t *testing.T, st *person.Store, c, id, script, output string) int64 {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"command": script})
	calls, _ := json.Marshal([]llm.ToolCall{llmtest.Call(id, "shell", string(args))})
	put(t, st, c, person.Message{Role: "assistant", ToolCalls: calls})
	return put(t, st, c, person.Message{Role: "tool", Name: "shell", ToolCallID: id, Content: output})
}

const fault = "ld: undefined symbol: heron_open (E4417)"

func TestRereadFindsWhatASummaryLeftOut(t *testing.T) {
	st := testStore(t)
	p := testPersona(t, st, "scribe")
	c, other := testConversation(t, st, p), testConversation(t, st, p)
	elsewhere := put(t, st, other, person.Message{Role: "user", Content: "undefined symbol in the other conversation"})
	put(t, st, c, person.Message{Role: "user", Content: "build it"})
	script := strings.Repeat("echo step\n", 40) + "make \"heron\""
	built := ranBuild(t, st, c, "b", script, strings.Repeat("compiling\n", 200)+fault+"\n"+strings.Repeat("cleaning\n", 200))
	covers := put(t, st, c, person.Message{Role: "assistant", Content: "It failed to link."})
	if err := st.AppendCompaction(c, "The build failed.", covers); err != nil {
		t.Fatal(err)
	}

	fake := &llmtest.Fake{Turns: []llmtest.Turn{
		reread(`{"find": ["undefined symbol"]}`),
		reread(`{"find": ["the heron symbol was undefined"]}`),
		reread(`{"find": ["make \"heron\""]}`),
		reread(fmt.Sprintf(`{"message": %d}`, built)),
		reread(fmt.Sprintf(`{"message": %d}`, elsewhere)),
		{Text: "ok"},
	}}
	a := rereading(t, st, c, fake, 40000)
	if err := a.Submit(context.Background(), "what was the undefined symbol?"); err != nil {
		t.Fatal(err)
	}
	said := func(n int) string { return result(fake.Requests[n]).Content }
	got := said(1)
	if !strings.Contains(got, fault) || !strings.Contains(got, fmt.Sprintf("message %d, result of shell", built)) || !strings.HasPrefix(got, "[Found: 1 place that") {
		t.Errorf("a search by phrase said %q", got)
	}
	if strings.Contains(got, "other conversation") || strings.Contains(got, "what was the") {
		t.Errorf("the search reached another conversation, or what is still in view: %q", got)
	}
	if got := said(2); !strings.Contains(got, fault) || !strings.Contains(got, "some of the words") {
		t.Errorf("a search by loose words said %q", got)
	}
	if got := said(3); !strings.Contains(got, "Called shell") || !strings.Contains(got, `make "heron"`) {
		t.Errorf("a search for a command said %q", got)
	}
	if got := said(4); !strings.Contains(got, fault) || !strings.Contains(got, "compiling") {
		t.Errorf("the message read whole is %q", got)
	}
	if got := said(5); !strings.HasPrefix(got, "error:") {
		t.Errorf("a number from another conversation gave %q", got)
	}
}

func TestAClearedResultSaysHowToHaveItBack(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	put(t, st, c, person.Message{Role: "user", Content: "build it"})
	built := ranBuild(t, st, c, "b", "make", fault+strings.Repeat("\ncleaning", 200))
	kept := ranBuild(t, st, c, "k", "true", "short enough to stay: E4417")
	a := rereading(t, st, c, &llmtest.Fake{}, 40000)
	seam := a.toolCtx.Earlier
	if gone, err := seam.Gone(); err != nil || len(gone) != 0 {
		t.Fatalf("before anything is condensed, gone = %+v, %v", gone, err)
	}
	if n := a.reclaimToolOutputs(len(a.history)); n != 1 {
		t.Fatalf("cleared %d results", n)
	}
	if got, want := a.history[2].Content, fmt.Sprintf("reread message %d to have it back", built); !strings.HasSuffix(got, want) {
		t.Errorf("in its place is %q, want it to end %q", got, want)
	}
	gone, err := seam.Gone()
	if err != nil || len(gone) != 1 || gone[0].Number != built {
		t.Errorf("gone = %+v, %v; want message %d and not %d", gone, err, built, kept)
	}
}

func TestRereadStopsAtAFreshStart(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	before := put(t, st, c, person.Message{Role: "user", Content: "the old word is curlew"})
	a := rereading(t, st, c, &llmtest.Fake{}, 40000)
	if _, err := a.Clear(context.Background()); err != nil {
		t.Fatal(err)
	}
	covers := put(t, st, c, person.Message{Role: "user", Content: "the new word is dunlin"})
	if err := st.AppendCompaction(c, "A word was given.", covers); err != nil {
		t.Fatal(err)
	}
	seam := rereading(t, st, c, &llmtest.Fake{}, 40000).toolCtx.Earlier
	gone, err := seam.Gone()
	if err != nil || len(gone) != 1 || !strings.Contains(gone[0].Text, "dunlin") {
		t.Errorf("gone = %+v, %v", gone, err)
	}
	if _, err := seam.Message(before); err == nil {
		t.Error("a message from before the fresh start was read by its number")
	}
}

func TestRereadIsOfferedOnlyWhereSomethingIsCondensed(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	for window, want := range map[int]bool{0: false, 40000: true} {
		fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "ok"}}}
		if err := rereading(t, st, c, fake, window).Submit(context.Background(), "hello"); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(fake.Offered[0], tools.RereadToolName); got != want {
			t.Errorf("with a window of %d it was offered: %v", window, got)
		}
	}
}
