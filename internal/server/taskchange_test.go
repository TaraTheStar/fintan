// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// A persona reads its own task and proposes that it be different. The task
// stays as it was until its person approves, and keeps its number after.
func TestAPersonaProposesAChangeToATask(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	teal := ada.newPersona("Teal", "")
	ada.ok(ada.touch("task.create", daily(wren, "Check the release page.")))
	ada.ok(ada.touch("task.create", daily(teal, "Count the axolotls.")))
	task := ada.ok(ada.get("/api/tasks")).list("tasks")[0]
	propose := func(args string) map[string]any {
		t.Helper()
		r.model.Turns = []llmtest.Turn{{ToolCalls: call("propose_task", args)}, {Text: "It is waiting."}}
		ada.say(ada.newConversation(wren), "change the release task")
		props := ada.ok(ada.get("/api/tasks")).list("proposals")
		if len(props) != 1 {
			t.Fatalf("proposals = %v", props)
		}
		return props[0]
	}

	c := ada.newConversation(wren)
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("read_tasks", `{}`)}, {ToolCalls: call("read_tasks", `{"id":1}`)}, {ToolCalls: call("read_tasks", `{"id":2}`)}, {Text: "Read."}}
	ada.say(c, "what do you run?")
	read := string(ada.ok(ada.get("/api/conversations/" + c)).raw)
	if !strings.Contains(read, "Check the release page.") || strings.Contains(read, "axolotls") || !strings.Contains(read, "You have no task #2") {
		t.Errorf("the persona read %s", read)
	}

	prop := propose(`{"task":1,"prompt":"Name the new version."}`)
	if prop["task"] != task["id"] || fmt.Sprint(prop["changes"]) != "the prompt" || prop["stale"] != nil {
		t.Errorf("the page is given %v", prop)
	}
	params := map[string]any{"proposal": prop["id"]}
	if got := ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": params}); got.status != 400 {
		t.Errorf("a change approved as a new task: %d", got.status)
	}
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.edit", "params": params}))
	if begin.str("detail") != "Name the new version." || !strings.Contains(begin.str("summary"), `"Wren" proposed this. It changes the prompt. Change the task`) {
		t.Errorf("the approval shows %q / %q", begin.str("summary"), begin.str("detail"))
	}
	if now := ada.ok(ada.get("/api/tasks")).list("tasks")[0]; now["prompt"] != "Check the release page." {
		t.Errorf("the task changed before its person approved: %v", now)
	}
	ada.ok(ada.touch("task.edit", params))
	out := ada.ok(ada.get("/api/tasks"))
	if ts := out.list("tasks"); len(ts) != 2 || ts[0]["id"] != task["id"] || ts[0]["prompt"] != "Name the new version." || ts[0]["recurrence"] != task["recurrence"] {
		t.Errorf("after approving: %s", out.raw)
	}
	if len(out.list("proposals")) != 0 || len(ada.ok(ada.get("/api/notices?unread=1")).list("notices")) != 0 {
		t.Error("the proposal or its notice is still waiting")
	}

	// One its person has overtaken cannot undo what they did.
	prop = propose(`{"task":1,"daily":"09:15"}`)
	mine := daily(wren, "Written by hand.")
	mine["id"] = task["id"]
	ada.ok(ada.touch("task.edit", mine))
	if now := ada.ok(ada.get("/api/tasks")).list("proposals"); len(now) != 1 || now[0]["stale"] != true {
		t.Errorf("an overtaken change is shown as %v", now)
	}
	if got := ada.post("/api/touch/begin", map[string]any{"action": "task.edit", "params": map[string]any{"proposal": prop["id"]}}); got.status != 409 {
		t.Errorf("an overtaken change could be approved: %d %s", got.status, got.raw)
	}
}
