// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
)

// A persona told that a memory is wrong asks for it to go. It stays until
// its person's passkey, which is shown the memory and not the model's words.
func TestAPersonaAsksToForget(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	teal := ada.newPersona("Teal", "")
	ada.ok(ada.touch("about.add", map[string]any{"title": "Tea and me", "body": "Call me Ada."}))
	c := ada.newConversation(wren)
	run := func(c, tool, args string) string {
		t.Helper()
		r.model.Turns = []llmtest.Turn{{ToolCalls: call(tool, args)}, {Text: "Done."}}
		ada.say(c, "go on")
		got := ada.toolResults(c)
		return got[len(got)-1]
	}
	waiting := func(c string) []map[string]any {
		t.Helper()
		return ada.ok(ada.get("/api/conversations/" + c + "/forgetting")).list("records")
	}
	memories := func() int {
		t.Helper()
		return len(ada.ok(ada.get("/api/personas/" + wren + "/memory")).list("records"))
	}

	run(c, "remember", `{"title":"Tea","body":"Drinks oolong."}`)
	run(c, "remember", `{"title":"Tea at night","body":"Drinks mint."}`)
	// Its own memories are numbered, and "about me" is not.
	got := run(c, "recall", `{"query":"tea"}`)
	if !strings.Contains(got, "Tea (#1, ") || !strings.Contains(got, "Tea at night (#2, ") || strings.Count(got, "#") != 2 || !strings.Contains(got, "Tea and me") {
		t.Fatalf("recall = %q", got)
	}

	if got := run(c, "forget", `{"memory":1}`); !strings.Contains(got, `#1, "Tea"`) || !strings.Contains(got, "still hold it") {
		t.Errorf("the persona was told %q", got)
	}
	run(c, "forget", `{"memory":1}`)
	if w := waiting(c); len(w) != 1 || w[0]["body"] != "Drinks oolong." || memories() != 2 {
		t.Fatalf("waiting = %v, with %d memories", w, memories())
	}
	if got := run(c, "forget", `{"memory":99}`); !strings.Contains(got, "you have no memory #99") {
		t.Errorf("a number that is no memory: %q", got)
	}
	// A sibling cannot name it, and its conversation is shown nothing.
	other := ada.newConversation(teal)
	if got := run(other, "forget", `{"memory":1}`); !strings.Contains(got, "you have no memory #1") || len(waiting(other)) != 0 {
		t.Errorf("a sibling asked for it: %q, %v", got, waiting(other))
	}

	// Declining keeps the memory.
	ada.ok(ada.do("DELETE", "/api/conversations/"+c+"/forgetting/1", nil))
	if len(waiting(c)) != 0 || memories() != 2 {
		t.Errorf("after declining: %v, with %d memories", waiting(c), memories())
	}

	run(c, "forget", `{"memory":1}`)
	params := map[string]any{"persona": wren, "id": 1}
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "memory.remove", "params": params}))
	if begin.str("detail") != "Tea\n\nDrinks oolong." || memories() != 2 {
		t.Errorf("the approval shows %q, with %d memories", begin.str("detail"), memories())
	}
	ada.ok(ada.touch("memory.remove", params))
	if len(waiting(c)) != 0 || memories() != 1 {
		t.Errorf("after approving: %v, with %d memories", waiting(c), memories())
	}
	if got := run(c, "recall", `{"query":"oolong"}`); !strings.Contains(got, "Nothing in memory matches") {
		t.Errorf("a forgotten memory was recalled: %q", got)
	}

	// Only so many wait at once.
	for i := range person.MaxForgetAsks + 1 {
		run(c, "remember", fmt.Sprintf(`{"title":"Fact %d"}`, i))
		got = run(c, "forget", fmt.Sprintf(`{"memory":%d}`, i+3))
	}
	if !strings.Contains(got, "already waiting") || len(waiting(c)) != person.MaxForgetAsks {
		t.Errorf("one past the limit: %q, with %d waiting", got, len(waiting(c)))
	}

	// They go with the conversation that asked.
	ada.ok(ada.touch("conversation.delete", map[string]any{"id": c}))
	if got := ada.get("/api/conversations/" + c + "/forgetting"); got.status != 404 {
		t.Errorf("a deleted conversation answers %d", got.status)
	}
}
