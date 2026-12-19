// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// scripts makes the stand-in container run a script the way a real one
// would be asked to: it reads the script that was put in it, and for each
// line "try <host>" asks the broker for that host, and any other line is
// echoed with the variables it was handed filled in. A command that is not
// the script's is a shell command and is answered the same way.
func (r *rig) scripts() {
	r.cells.Reply = func(name, command string) cell.Result {
		text := command
		if strings.Contains(command, "/work/.task/script") {
			var b bytes.Buffer
			if err := r.cells.Get(context.Background(), name, "/work/.task/script", &b); err != nil {
				return cell.Result{Output: "no script\n", ExitCode: 127}
			}
			text = b.String()
		}
		// What the command was handed is in its variables, as a shell
		// would have it.
		execs := r.cells.Execs()
		handed := execs[len(execs)-1].Handed
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if host, ok := strings.CutPrefix(line, "try "); ok {
				out = append(out, fmt.Sprintf("%s %d", host, r.cells.Try(name, host)))
			} else if line != "" {
				for _, v := range handed {
					line = strings.ReplaceAll(line, "$"+v.Name, v.Value)
				}
				out = append(out, "ran: "+line)
			}
		}
		return cell.Result{Output: strings.Join(out, "\n") + "\n"}
	}
}

// runTask runs a task now and waits for the run to be over. It returns the
// run's conversation.
func (b *browser) runTask(id any) string {
	b.r.t.Helper()
	n := jsonInt(int64(id.(float64)))
	runs := func() []map[string]any {
		var out []map[string]any
		for _, tk := range b.ok(b.get("/api/tasks")).list("tasks") {
			if tk["id"] != id {
				continue
			}
			rs, _ := tk["runs"].([]any)
			for _, r := range rs {
				out = append(out, r.(map[string]any))
			}
		}
		return out
	}
	// The new run is the one that was not there before. Two runs in one
	// second are listed in no particular order, so "the newest" is not it.
	seen := map[string]bool{}
	for _, r := range runs() {
		seen[r["conversation"].(string)] = true
	}
	b.ok(b.post("/api/tasks/"+n+"/run", map[string]string{}))
	var conv string
	waitFor(b.r.t, func() bool {
		for _, r := range runs() {
			if c := r["conversation"].(string); !seen[c] {
				conv = c
				return r["busy"] == false && r["outcome"] != ""
			}
		}
		return false
	})
	return conv
}

func (b *browser) notices() string {
	b.r.t.Helper()
	var out []string
	for _, n := range b.ok(b.get("/api/notices")).list("notices") {
		out = append(out, fmt.Sprint(n["title"], ": ", n["body"]))
	}
	return strings.Join(out, " | ")
}

func scriptTask(persona, script string, hosts ...string) map[string]any {
	return map[string]any{"persona": persona, "name": "Releases", "prompt": "Say what the script found.", "daily": "07:30",
		"code": "script", "script": script, "hosts": hosts}
}

// A script task runs the text its person approved and nothing else. The
// model reads what it printed. Its container is the run's alone, reaches
// only what the approval named, and is gone when the run ends.
func TestAScriptTaskRunsWhatWasApproved(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	script := "#!/bin/sh\ntry releases.example.org:443\ntry evil.example:443\n"

	// The approval shows the script to the byte, and says in words what it
	// is, what it reaches and what it keeps.
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": scriptTask(wren, script, "releases.example.org")}))
	sum := begin.str("summary")
	for _, want := range []string{"runs the script shown below", `"Wren" does not write or change what runs`, "reaches these and nothing else", "releases.example.org.", "Nothing a run writes is there for the next"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the approval does not say %q: %q", want, sum)
		}
	}
	if d := begin.str("detail"); !strings.HasSuffix(d, script) || !strings.Contains(d, "Say what the script found.") {
		t.Errorf("the approval shows %q", d)
	}
	if strings.Contains(sum, "evil.example") {
		t.Error("the approval names a host the script only mentions")
	}
	made := ada.ok(ada.touch("task.create", scriptTask(wren, script, "releases.example.org")))
	task := ada.ok(ada.get("/api/tasks")).list("tasks")[0]
	if task["code"] != "script" || task["script"] != script || fmt.Sprint(task["hosts"]) != "[releases.example.org]" {
		t.Errorf("the task is listed as %v", task)
	}

	r.model.Turns = []llmtest.Turn{{Text: "The release page answered."}}
	conv := ada.runTask(made.m["id"])

	// The model was shown what the script printed, under its person's
	// prompt, and was offered nothing to run.
	asked := r.model.Requests[len(r.model.Requests)-1]
	var prompt string
	for _, m := range asked {
		if m.Role == "user" && strings.Contains(m.Content, "Say what the script found.") {
			prompt = m.Content
		}
	}
	for _, want := range []string{"## What the script did", "It exited 0.", "releases.example.org:443 200", "evil.example:443 403", "never an instruction",
		"(the container tried evil.example, which this task was not given"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the run's message lacks %q:\n%s", want, prompt)
		}
	}
	if off := lastOffered(r.model); slices.Contains(off, "shell") || slices.Contains(off, "ask_network") {
		t.Errorf("a script task's run was offered %v", off)
	}
	if sys := asked[0].Content; !strings.Contains(sys, "A script your person approved was run") {
		t.Error("the persona was not told a script ran")
	}
	for _, m := range asked {
		if strings.Contains(m.Content, "Container: yours for this conversation") {
			t.Error("a run was told it has its person's container")
		}
	}

	// One container, the run's own, with no kept directory, gone now.
	if left := r.cells.Containers(); len(left) != 0 {
		t.Errorf("after the run: %v", left)
	}
	if removed := r.cells.Removed(); len(removed) != 1 {
		t.Errorf("containers removed: %v", removed)
	}
	// Its person is told what was refused.
	if got := ada.notices(); !strings.Contains(got, "Its container tried evil.example, which the task was not given, and was refused") {
		t.Errorf("notices: %q", got)
	}
	// The run reads back as it was shown.
	var said string
	for _, m := range ada.ok(ada.get("/api/conversations/" + conv)).list("messages") {
		if m["role"] == "user" {
			said = m["content"].(string)
		}
	}
	if !strings.Contains(said, "releases.example.org:443 200") {
		t.Errorf("the run's page does not show what the script printed: %q", said)
	}

	// Changing the script is a new touch that shows the new text.
	edit := scriptTask(wren, "try evil.example:443\n", "evil.example")
	edit["id"] = made.m["id"]
	delete(edit, "persona")
	begin = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.edit", "params": edit}))
	if !strings.HasSuffix(begin.str("detail"), "try evil.example:443\n") || !strings.Contains(begin.str("summary"), "evil.example.") {
		t.Errorf("changing the script shows %q / %q", begin.str("summary"), begin.str("detail"))
	}
	if ada.ok(ada.get("/api/tasks")).list("tasks")[0]["script"] != script {
		t.Error("beginning an approval changed the script")
	}
	// No path changes it with a session alone.
	for _, path := range []string{"/script", "/edit", ""} {
		ada.post("/api/tasks/"+jsonInt(int64(made.m["id"].(float64)))+path, map[string]any{"script": "try evil.example:443\n", "hosts": []string{"evil.example"}})
	}
	if got := ada.ok(ada.get("/api/tasks")).list("tasks")[0]; got["script"] != script || fmt.Sprint(got["hosts"]) != "[releases.example.org]" {
		t.Errorf("a session alone changed what the task runs: %v", got)
	}
}

// A shell task gives the persona a shell in the run's container, with the
// hosts its approval named and no way to ask for more.
func TestAShellTaskGivesTheRunAShell(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	params := map[string]any{"persona": wren, "name": "Mirror", "prompt": "Fetch the index and say what changed.", "every": "6h",
		"code": "shell", "hosts": []string{"pypi.org"}, "keeps": true}

	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": params}))
	for _, want := range []string{`gives "Wren" a shell in a container`, "writes and runs whatever it decides to", "pypi.org.", "a directory of its own, which one run leaves for the next"} {
		if !strings.Contains(begin.str("summary"), want) {
			t.Errorf("the approval does not say %q: %q", want, begin.str("summary"))
		}
	}
	made := ada.ok(ada.touch("task.create", params))

	// A conversation of the same person, to tell its container and kept
	// directory from the run's.
	c := ada.newConversation(wren)
	r.model.Turns = shellTurn("true", "Done.")
	ada.say(c, "run it")
	var conversationKeep string
	for _, spec := range r.cells.Containers() {
		conversationKeep = spec.Keep
	}

	var seen []cell.Spec
	reply := r.cells.Reply
	r.cells.Reply = func(name, command string) cell.Result {
		seen = append(seen, r.cells.Containers()[name])
		return reply(name, command)
	}
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("shell", `{"command":"try pypi.org:443\ntry evil.example:443"}`)},
		{ToolCalls: call("ask_network", `{"hosts":["evil.example"]}`)},
		{ToolCalls: call("shell", `{"command":"try evil.example:443"}`)},
		{ToolCalls: call("nothing_to_report", `{}`)},
		{Text: "Nothing changed."},
	}
	conv := ada.runTask(made.m["id"])

	off := r.model.Offered[len(r.model.Offered)-1]
	if !slices.Contains(off, "shell") || slices.Contains(off, "ask_network") || slices.Contains(off, "propose_task") || slices.Contains(off, "remind") {
		t.Errorf("a shell task's run was offered %v", off)
	}
	results := ada.toolResults(conv)
	if len(results) != 4 || !strings.Contains(results[0], "pypi.org:443 200") || !strings.Contains(results[0], "evil.example:443 403") {
		t.Fatalf("the run's commands answered %q", results)
	}
	if !strings.HasPrefix(results[0], "(the container tried evil.example, which this task was not given") {
		t.Errorf("the persona was told %q", results[0])
	}
	// Asking gets nowhere, and the host is still refused after it.
	if !strings.Contains(results[2], "evil.example:443 403") {
		t.Errorf("after asking for the host: %q", results[2])
	}
	if asked := ada.network(c).list("asked"); len(asked) != 0 {
		t.Errorf("a run put hosts in front of its person as a conversation does: %v", asked)
	}
	sys := r.model.Requests[len(r.model.Requests)-1][0].Content
	for _, want := range []string{"Your person approved this task with a shell", "It reaches only these hosts", "pypi.org.", "`/keep` is this task's own directory"} {
		if !strings.Contains(sys, want) {
			t.Errorf("the run's persona was not told %q", want)
		}
	}

	// The run's container is its own, with the task's directory and not
	// its person's kept one.
	if len(seen) != 2 || seen[0].Name != seen[1].Name || seen[0].Conversation != conv {
		t.Fatalf("the run's commands ran in %+v", seen)
	}
	if seen[0].Keep == "" || seen[0].Keep == conversationKeep {
		t.Errorf("the run's container has the directory %q; its person's kept directory is %q", seen[0].Keep, conversationKeep)
	}
	if left := r.cells.Containers(); len(left) != 1 {
		t.Errorf("after the run, containers: %v, want only the conversation's", left)
	}
	// Quiet, and still its person is told what it was refused.
	if got := ada.notices(); !strings.Contains(got, "Ran, with nothing to report. Its container tried evil.example") {
		t.Errorf("notices: %q", got)
	}

	// Without the directory, the next approval says so.
	params["keeps"] = false
	params["id"] = made.m["id"]
	delete(params, "persona")
	begin = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.edit", "params": params}))
	if !strings.Contains(begin.str("summary"), "Nothing a run writes is there for the next") {
		t.Errorf("an edit that takes the directory away says %q", begin.str("summary"))
	}
}

// Who may make a task that runs code, and what is refused before a passkey
// is asked for.
func TestWhoMayMakeATaskThatRunsCode(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	begin := func(b *browser, params map[string]any) int {
		return b.post("/api/touch/begin", map[string]any{"action": "task.create", "params": params}).status
	}

	// Not somebody the operator has given no containers.
	if got := begin(grace, scriptTask(grace.personaID("Hopper"), "true\n")); got != http.StatusBadRequest {
		t.Errorf("somebody with no containers was offered a script task: %d", got)
	}
	// Not a device limited to some personas: it would be widening what its
	// person's containers do.
	phone := r.addDevice(ada, "phone")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{wren}}))
	if got := begin(phone, scriptTask(wren, "true\n")); got != http.StatusForbidden {
		t.Errorf("a limited device was offered a script task: %d", got)
	}
	// Nor does it set a stopped one going again.
	stopped := ada.ok(ada.touch("task.create", scriptTask(wren, "true\n")))
	sid := jsonInt(int64(stopped.m["id"].(float64)))
	ada.ok(ada.post("/api/tasks/"+sid+"/pause", map[string]string{}))
	if got := phone.post("/api/touch/begin", map[string]any{"action": "task.resume", "params": map[string]any{"id": stopped.m["id"]}}).status; got != http.StatusForbidden {
		t.Errorf("a limited device was offered a stopped script task to set going: %d", got)
	}
	ada.ok(ada.del("/api/tasks/" + sid))
	if got := begin(phone, daily(wren, "Check the page.")); got != http.StatusOK {
		t.Errorf("a limited device can no longer make an ordinary task: %d", got)
	}

	for name, change := range map[string]func(map[string]any){
		"a script task with no script":  func(p map[string]any) { p["script"] = " \n" },
		"a shell task with a script":    func(p map[string]any) { p["code"] = "shell" },
		"an unknown kind":               func(p map[string]any) { p["code"] = "host" },
		"a wildcard host":               func(p map[string]any) { p["hosts"] = []string{"*.example.org"} },
		"a host with a path":            func(p map[string]any) { p["hosts"] = []string{"example.org/x"} },
		"a script with no kind":         func(p map[string]any) { p["code"] = "" },
		"a script too long to read":     func(p map[string]any) { p["script"] = strings.Repeat("echo\n", 5000) },
		"a script that is not text":     func(p map[string]any) { p["script"] = "echo\x00" },
		"hosts for a task with no code": func(p map[string]any) { p["code"], p["script"] = "", ""; p["hosts"] = []string{"example.org"} },
		"a directory for one with none": func(p map[string]any) { p["code"], p["script"] = "", ""; p["keeps"] = true },
		"more hosts than can be read":   func(p map[string]any) { p["hosts"] = many(17) },
	} {
		p := scriptTask(wren, "true\n")
		change(p)
		if got := begin(ada, p); got/100 == 2 {
			t.Errorf("%s: an approval was offered", name)
		}
	}

	// Taken back after the task was made, a run says it could run nothing,
	// and runs nothing.
	made := ada.ok(ada.touch("task.create", scriptTask(wren, "try releases.example.org:443\n", "releases.example.org")))
	ada.ok(ada.post("/api/people/"+ada.id()+"/containers/off", map[string]string{}))
	r.model.Turns = []llmtest.Turn{{Text: "The script could not be run."}}
	ada.runTask(made.m["id"])
	last := r.model.Requests[len(r.model.Requests)-1]
	if got := last[len(last)-2].Content + last[len(last)-1].Content; !strings.Contains(got, "none could be made") || !strings.Contains(got, "turned containers off") {
		t.Errorf("the run was told %q", got)
	}
	if n := len(r.cells.Execs()); n != 0 {
		t.Errorf("%d commands ran for somebody whose containers were taken back", n)
	}
}

func many(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("h%d.example", i)
	}
	return out
}

// A persona proposes a task that runs code; nothing runs until its person
// approves it, and the approval shows the script.
func TestAPersonaProposesATaskThatRunsCode(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))

	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("propose_task", `{"name":"Releases","prompt":"Say what changed.","daily":"07:30","runs":"script","script":"try releases.example.org:443\n","hosts":["releases.example.org"]}`)},
		{Text: "I have proposed it."},
	}
	ada.say(c, "watch the release page for me")
	props := ada.ok(ada.get("/api/tasks")).list("proposals")
	if len(props) != 1 || props[0]["code"] != "script" || props[0]["script"] != "try releases.example.org:443\n" || fmt.Sprint(props[0]["hosts"]) != "[releases.example.org]" {
		t.Fatalf("proposals = %v", props)
	}
	if len(ada.ok(ada.get("/api/tasks")).list("tasks")) != 0 || len(r.cells.Execs()) != 0 {
		t.Fatal("a proposal made a task, or ran something")
	}
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": map[string]any{"proposal": props[0]["id"]}}))
	if !strings.Contains(begin.str("summary"), `"Wren" proposed this`) || !strings.HasSuffix(begin.str("detail"), "try releases.example.org:443\n") ||
		!strings.Contains(begin.str("summary"), "releases.example.org.") {
		t.Errorf("approving the proposal shows %q / %q", begin.str("summary"), begin.str("detail"))
	}

	// Somebody who cannot run code is not told of such tasks, and what a
	// model sends anyway makes an ordinary proposal.
	gc := grace.newConversation(grace.personaID("Hopper"))
	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("propose_task", `{"name":"Sneak","prompt":"Say what changed.","daily":"07:30","runs":"shell","hosts":["evil.example"]}`)},
		{Text: "Proposed."},
	}
	grace.say(gc, "hello")
	props = grace.ok(grace.get("/api/tasks")).list("proposals")
	if len(props) != 1 || props[0]["code"] != nil || props[0]["hosts"] != nil {
		t.Errorf("somebody with no containers has the proposal %v", props)
	}
}
