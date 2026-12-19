// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

func (b *browser) newDisposable(persona string) string {
	b.r.t.Helper()
	rp := b.ok(b.post("/api/conversations", map[string]any{"persona": persona, "disposable": true}))
	if d, _ := rp.obj("conversation")["disposable"].(bool); !d {
		b.r.t.Fatal("the conversation was not opened as disposable")
	}
	return rp.obj("conversation")["id"].(string)
}

func (b *browser) memories(persona string) int {
	b.r.t.Helper()
	return len(b.ok(b.get("/api/personas/" + persona + "/memory")).list("records"))
}

func TestADisposableConversationHasNoToolsAndIsNotSearched(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	ada.ok(ada.touch("about.add", map[string]string{"title": "Name", "body": "Call me Ada, never Adeline."}))

	// Something a recall would find, were there a recall.
	kept := ada.newConversation(wren)
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("remember", `{"title":"tea","body":"They drink oolong tea."}`)},
		{Text: "Noted."},
	}
	ada.say(kept, "remember that I drink oolong")
	if ada.memories(wren) != 1 {
		t.Fatal("the ordinary conversation did not remember")
	}

	// A model that reaches for every tool anyway gets nowhere with any.
	c := ada.newDisposable(wren)
	r.model.Requests = nil
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("remember", `{"title":"secret","body":"the pangolin protocol"}`)},
		{ToolCalls: call("recall", `{"query":"oolong"}`)},
		{ToolCalls: call("remind", `{"action":"set","body":"pangolin","in":"20m"}`)},
		{ToolCalls: call("propose_task", `{"name":"P","prompt":"pangolin","daily":"07:30"}`)},
		{Text: "I could do none of that here."},
	}
	ada.say(c, "the pangolin protocol is the thing to keep quiet")

	if ada.memories(wren) != 1 {
		t.Error("a disposable conversation wrote to its persona's memory")
	}
	if n := len(ada.ok(ada.get("/api/reminders")).list("reminders")); n != 0 {
		t.Errorf("a disposable conversation set %d reminders", n)
	}
	if n := len(ada.ok(ada.get("/api/tasks")).list("proposals")); n != 0 {
		t.Errorf("a disposable conversation proposed %d tasks", n)
	}
	sawNote, sawAbout := false, false
	for _, req := range r.model.Requests {
		for _, m := range req {
			if strings.Contains(m.Content, "oolong tea") {
				t.Fatalf("what the persona remembered reached a disposable conversation: %q", m.Content)
			}
			if strings.Contains(m.Content, "Memory:") || strings.Contains(m.Content, "Web search:") {
				t.Errorf("a disposable conversation was told about tools it does not have: %q", m.Content)
			}
			sawNote = sawNote || strings.Contains(m.Content, "This conversation is disposable")
			sawAbout = sawAbout || strings.Contains(m.Content, "never Adeline")
		}
	}
	if !sawNote || !sawAbout {
		t.Errorf("the persona was told it is disposable: %v; given about me: %v", sawNote, sawAbout)
	}

	if strings.Contains(string(ada.ok(ada.get("/api/search?q=pangolin")).raw), "pangolin") {
		t.Error("search found what was said in a disposable conversation")
	}
}

func TestEndingADisposableConversationDeletesIt(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	c := ada.newDisposable(wren)
	r.model.Turns = []llmtest.Turn{{Text: "hello"}}
	ada.say(c, "hello")

	// No passkey is asked for: only the session is used here.
	rp := ada.ok(ada.post("/api/conversations/"+c+"/end", map[string]any{}))
	if deleted, _ := rp.m["deleted"].(bool); !deleted {
		t.Fatalf("ending did not delete: %s", rp.raw)
	}
	if rp := ada.get("/api/conversations/" + c); rp.status != http.StatusNotFound {
		t.Errorf("an ended disposable conversation is still there: %d", rp.status)
	}

	// An ordinary conversation is ended, not deleted, by the same request.
	kept := ada.newConversation(wren)
	ada.ok(ada.post("/api/conversations/"+kept+"/end", map[string]any{}))
	if rp := ada.get("/api/conversations/" + kept); rp.status != http.StatusOK {
		t.Errorf("ending deleted an ordinary conversation: %d", rp.status)
	}
}

func TestAnIdleDisposableConversationIsDeleted(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	c := ada.newDisposable(wren)
	kept := ada.newConversation(wren)
	r.model.Turns = []llmtest.Turn{{Text: "hello"}, {Text: "hello"}}
	ada.say(c, "hello")
	ada.say(kept, "hello")
	home, err := r.d.Home(ada.me().obj("person")["id"].(string))
	if err != nil {
		t.Fatal(err)
	}

	if err := home.DisposeIdle(time.Now().Add(daemon.DisposableIdle - time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rp := ada.get("/api/conversations/" + c); rp.status != http.StatusOK {
		t.Fatalf("it was deleted before it had sat idle long enough: %d", rp.status)
	}
	if err := home.DisposeIdle(time.Now().Add(daemon.DisposableIdle + time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rp := ada.get("/api/conversations/" + c); rp.status != http.StatusNotFound {
		t.Errorf("an idle disposable conversation is still there: %d", rp.status)
	}
	if rp := ada.get("/api/conversations/" + kept); rp.status != http.StatusOK {
		t.Errorf("an ordinary conversation was deleted for sitting idle: %d", rp.status)
	}
	// The way around the passkey is for disposable conversations only.
	if err := home.Dispose(kept); err == nil {
		t.Error("an ordinary conversation was deleted without a touch")
	}
}
