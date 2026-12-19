// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
)

// onDisk reports the files under the box's data directory that hold a
// text, read as bytes.
func (r *rig) onDisk(text string) []string {
	r.t.Helper()
	var held []string
	err := filepath.WalkDir(r.dataDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(text)) {
			rel, _ := filepath.Rel(r.dataDir, path)
			held = append(held, rel)
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return held
}

// A conversation held through the real handlers leaves none of its words in
// anything the box writes: not the database, not its log, not the box's own
// log. With the key away it cannot be read through the box either, and with
// the key back it is all there.
func TestAConversationIsSealedOnTheBox(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	conv := ada.newConversation(wren)
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("recall", `{"query":"capybara"}`)},
		{Text: "The marmoset is asleep in the fig tree."},
	}
	ada.say(conv, "where has the marmoset gone")
	ada.ok(ada.post("/api/conversations/"+conv+"/title", map[string]string{"title": "The okapi file"}))

	for _, word := range []string{"marmoset", "capybara", "okapi", "fig tree"} {
		if held := r.onDisk(word); len(held) != 0 {
			t.Errorf("%q is readable on the box's disk, in %v", word, held)
		}
		if strings.Contains(r.logs.String(), word) {
			t.Errorf("%q is in the box's log", word)
		}
	}
	// The check can fail: what is not sealed is found.
	if held := r.onDisk(conv); len(held) == 0 {
		t.Fatal("the conversation's id was not found on disk either")
	}

	if got := ada.ok(ada.get("/api/search?q=marmoset")); len(got.list("messages")) != 2 {
		t.Fatalf("search while unlocked = %s", got.raw)
	}

	ada.home().Lock()
	for _, path := range []string{"/api/conversations/" + conv, "/api/conversations", "/api/search?q=marmoset"} {
		if rp := ada.get(path); rp.status != http.StatusLocked || strings.Contains(string(rp.raw), "marmoset") {
			t.Fatalf("%s with the key away: %d %s", path, rp.status, rp.raw)
		}
	}
	// The store itself refuses, whatever a handler does.
	if _, err := ada.home().Store.Messages(conv); err == nil {
		t.Fatal("the store read a sealed conversation with the key away")
	}

	ada.ok(ada.unlock())
	got := ada.ok(ada.get("/api/conversations/" + conv))
	if raw := string(got.raw); !strings.Contains(raw, "where has the marmoset gone") || !strings.Contains(raw, "fig tree") || !strings.Contains(raw, "The okapi file") {
		t.Fatalf("after unlocking: %s", raw)
	}
	if got := ada.ok(ada.get("/api/search?q=marmoset")); len(got.list("messages")) != 2 {
		t.Fatalf("search after unlocking = %s", got.raw)
	}
	// The conversation goes on, replaying what was sealed.
	r.model.Turns = []llmtest.Turn{{Text: "Still asleep."}}
	ada.say(conv, "and now?")
	var replayed strings.Builder
	for _, m := range r.model.Requests[len(r.model.Requests)-1] {
		replayed.WriteString(m.Content + "\n")
	}
	if !strings.Contains(replayed.String(), "where has the marmoset gone") || !strings.Contains(replayed.String(), "fig tree") {
		t.Fatalf("the model was not sent the conversation so far: %s", replayed.String())
	}
}

// Locking stops an answer that is being written, and what the box kept in
// memory of the conversation goes with the key.
func TestLockingStopsAnAnswerAndForgetsWhatWasHeld(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	conv := ada.newConversation(ada.personaID("Wren"))
	r.model.Turns = []llmtest.Turn{{Text: "The tamarin is in the garden."}}
	ada.say(conv, "where is the tamarin")
	head := ada.home().Bus.SeqHead()

	gate := make(chan struct{}) // never opened
	r.gate.set(&blocking{inner: r.model, gate: gate})
	ada.ok(ada.post("/api/conversations/"+conv+"/messages", map[string]string{"text": "and now?"}))
	ada.home().Lock()
	deadline := time.Now().Add(5 * time.Second)
	for ada.home().Busy(conv) {
		if time.Now().After(deadline) {
			t.Fatal("the answer went on being written after the key was dropped")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The ring kept the last answers for a page that reconnects.
	events, cancel := ada.home().Bus.Subscribe(0)
	defer cancel()
	select {
	case e := <-events:
		if e.Seq <= head {
			t.Fatalf("an event from before the lock is still held: %+v", e)
		}
	default:
	}
}

// A proposal is what a persona said, so the notice that announces it, which
// is not sealed, does not carry its words.
func TestAProposalsNoticeDoesNotCarryItsWords(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	conv := ada.newConversation(ada.personaID("Wren"))
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("propose_task", `{"name":"Tamarin watch","prompt":"Look for the binturong.","daily":"07:30"}`)},
		{Text: "Proposed."},
	}
	ada.say(conv, "watch for it")
	notices := ada.ok(ada.get("/api/notices"))
	if raw := string(notices.raw); !strings.Contains(raw, "proposal") || strings.Contains(raw, "Tamarin") || strings.Contains(raw, "binturong") {
		t.Fatalf("notices = %s", raw)
	}
	for _, word := range []string{"Tamarin", "binturong"} {
		if held := r.onDisk(word); len(held) != 0 {
			t.Errorf("%q is readable on disk, in %v", word, held)
		}
	}
	if got := ada.ok(ada.get("/api/tasks")); !strings.Contains(string(got.raw), "Tamarin watch") {
		t.Fatalf("the Tasks page is not given the proposal: %s", got.raw)
	}
}

// Somebody who was on the box before conversations were sealed is in the
// clear until they next unlock. The operator is told who, and nothing of
// what; their first unlock seals it.
func TestSomebodyNotYetSealedIsNamedToTheOperator(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	link := ada.ok(ada.touch("person.invite", map[string]string{"name": "Grace"})).str("link")
	// Grace arrives without giving the box a secret, so no key is made:
	// she stands for somebody whose passkey was made before any was asked
	// for.
	grace := r.browser()
	grace.mute = true
	grace.ok(grace.join(tokenOf(t, link), "Grace", "Finch", "tablet"))
	home := grace.home()
	personas, err := home.Store.Personas()
	if err != nil || len(personas) != 1 {
		t.Fatalf("personas = %+v, %v", personas, err)
	}
	conv, err := home.Store.NewConversation(personas[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.Store.AppendMessage(conv.ID, person.Message{Role: "user", Content: "the aardwolf affair"}); err != nil {
		t.Fatal(err)
	}
	if held := r.onDisk("aardwolf"); len(held) == 0 {
		t.Fatal("what was said before there was a key is not on disk, so the test shows nothing")
	}

	unsealed := func() map[string]bool {
		t.Helper()
		out := map[string]bool{}
		got := ada.ok(ada.get("/api/people"))
		if strings.Contains(string(got.raw), "aardwolf") {
			t.Fatalf("the operator was shown what somebody said: %s", got.raw)
		}
		for _, p := range got.list("people") {
			out[p["name"].(string)] = p["unsealed"].(bool)
		}
		return out
	}
	if got := unsealed(); !got["Grace"] || got["Ada"] {
		t.Fatalf("before she unlocks: %v", got)
	}

	grace.mute = false
	if rp := grace.ok(grace.unlock()); rp.m["locked"] != false {
		t.Fatalf("her first unlock: %s", rp.raw)
	}
	if held := r.onDisk("aardwolf"); len(held) != 0 {
		t.Fatalf("after her first unlock it is still readable in %v", held)
	}
	if got := unsealed(); got["Grace"] {
		t.Fatalf("after she unlocks: %v", got)
	}
	if got := grace.ok(grace.get("/api/conversations/" + conv.ID)); !strings.Contains(string(got.raw), "the aardwolf affair") {
		t.Fatalf("she cannot read what she said before: %s", got.raw)
	}
}
