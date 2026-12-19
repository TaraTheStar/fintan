// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

func (b *browser) id() string { return b.me().obj("person")["id"].(string) }

// give has the operator let somebody run code, with a touch.
func (r *rig) give(operator, who *browser) {
	r.t.Helper()
	operator.ok(operator.touch("containers.give", map[string]string{"person": who.id()}))
}

// lastOffered is the tools the model was offered at its most recent call.
func lastOffered(f *llmtest.Fake) []string { return f.Offered[len(f.Offered)-1] }

// toolResults is what the tools answered in a conversation, in order.
func (b *browser) toolResults(conversation string) []string {
	b.r.t.Helper()
	var out []string
	for _, m := range b.ok(b.get("/api/conversations/" + conversation)).list("messages") {
		if m["role"] == "tool" {
			out = append(out, m["content"].(string))
		}
	}
	return out
}

func shellTurn(command, then string) []llmtest.Turn {
	return []llmtest.Turn{
		{ToolCalls: call("shell", `{"command":"`+command+`"}`)},
		{Text: then},
	}
}

// Nobody has a shell until the operator gives them one, the operator
// included, and then only they do.
func TestAShellIsOnlyForSomebodyTheOperatorGaveContainers(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	c := ada.newConversation(ada.personaID("Wren"))

	// Not offered, and a model that asks anyway runs nothing.
	r.model.Turns = shellTurn("id", "I have no shell.")
	ada.say(c, "run id")
	if slices.Contains(r.model.Offered[0], "shell") {
		t.Fatal("the operator was offered a shell nobody gave them")
	}
	if n := len(r.cells.Execs()); n != 0 {
		t.Fatalf("%d commands ran for somebody with no containers", n)
	}
	if got := ada.toolResults(c); len(got) != 1 || strings.Contains(got[0], "exit") {
		t.Errorf("the refused call answered %q", got)
	}
	if strings.Contains(r.model.Requests[0][len(r.model.Requests[0])-1].Content, "Container:") {
		t.Error("a persona with no container was told of one")
	}

	// Given with a touch, the same conversation has it at its next message.
	r.give(ada, ada)
	r.cells.Reply = func(_, command string) cell.Result { return cell.Result{Output: "uid=0(root)\n"} }
	r.model.Turns = shellTurn("id", "You are root in there.")
	ada.say(c, "run id")
	if !slices.Contains(lastOffered(r.model), "shell") {
		t.Fatal("a person given containers was not offered the shell")
	}
	execs := r.cells.Execs()
	if len(execs) != 1 || execs[0].Command != "id" {
		t.Fatalf("commands run: %+v", execs)
	}
	if got := ada.toolResults(c); got[len(got)-1] != "uid=0(root)" {
		t.Errorf("the model was given %q", got[len(got)-1])
	}
	// The persona is told it has one, and that it starts with no network.
	state := r.model.Requests[len(r.model.Requests)-1]
	if last := state[len(state)-1].Content + state[len(state)-2].Content; !strings.Contains(last, "Container: yours for this conversation") || !strings.Contains(last, "to begin with is none") {
		t.Errorf("the persona was not told of its container")
	}

	// Grace was given nothing.
	gc := grace.newConversation(grace.personaID("Hopper"))
	r.model.Turns = shellTurn("id", "I have no shell.")
	grace.say(gc, "run id")
	if slices.Contains(lastOffered(r.model), "shell") || len(r.cells.Execs()) != 1 {
		t.Error("somebody the operator gave nothing was offered a shell, or ran a command")
	}
}

// Giving is the operator's alone, takes a touch, and says who.
func TestOnlyTheOperatorGivesContainers(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")

	for name, b := range map[string]*browser{"another person, to themselves": grace} {
		if rp := b.touch("containers.give", map[string]string{"person": grace.id()}); rp.status != http.StatusForbidden {
			t.Errorf("%s: %d", name, rp.status)
		}
	}
	work := r.addDevice(ada, "work laptop")
	ada.ok(ada.post("/api/devices/"+work.deviceID()+"/narrow", map[string]any{"personas": []string{ada.personaID("Wren")}}))
	if rp := work.touch("containers.give", map[string]string{"person": grace.id()}); rp.status != http.StatusForbidden {
		t.Errorf("a device limited to some personas gave containers: %d", rp.status)
	}
	if rp := ada.touch("containers.give", map[string]string{"person": "nobody"}); rp.status/100 == 2 {
		t.Error("containers were given to nobody")
	}
	// No path gives them with a session alone.
	for _, path := range []string{"/api/people/" + grace.id() + "/containers", "/api/people/" + grace.id() + "/containers/on", "/api/people/" + grace.id() + "/containers/give"} {
		if rp := ada.post(path, map[string]string{}); rp.status/100 == 2 {
			t.Errorf("POST %s gave containers with a session alone", path)
		}
	}

	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "containers.give", "params": map[string]string{"person": grace.id()}}))
	if s := begin.str("summary"); !strings.Contains(s, `"Grace"`) || !strings.Contains(s, "run code") {
		t.Errorf("the approval says %q", s)
	}
	// Beginning gives nothing.
	people := func() map[string]bool {
		out := map[string]bool{}
		rp := ada.ok(ada.get("/api/people"))
		if rp.m["containers"] != true {
			t.Error("the People page is not told the box can run containers")
		}
		for _, p := range rp.list("people") {
			out[p["name"].(string)] = p["containers"].(bool)
		}
		return out
	}
	if got := people(); got["Grace"] || got["Ada"] {
		t.Fatalf("before any approval: %v", got)
	}
	r.give(ada, grace)
	if got := people(); !got["Grace"] || got["Ada"] {
		t.Fatalf("after giving Grace: %v", got)
	}
}

// Each person's containers are their own: another name, another range of
// host users, and nothing one says reaches the other's.
func TestPeoplesContainersAreApart(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	r.give(ada, grace)

	ac := ada.newConversation(ada.personaID("Wren"))
	ac2 := ada.newConversation(ada.personaID("Wren"))
	gc := grace.newConversation(grace.personaID("Hopper"))
	for _, s := range []struct {
		b    *browser
		conv string
	}{{ada, ac}, {ada, ac2}, {grace, gc}, {ada, ac}} {
		r.model.Turns = shellTurn("true", "Done.")
		s.b.say(s.conv, "run it")
	}
	made := r.cells.Containers()
	if len(made) != 3 {
		t.Fatalf("%d containers for three conversations", len(made))
	}
	ranges := map[string]int{}
	for name, spec := range made {
		if strings.Contains(name, spec.Person) || strings.Contains(name, spec.Conversation) {
			t.Errorf("the container's name %q shows whose it is", name)
		}
		if r, ok := ranges[spec.Person]; ok && r != spec.Range {
			t.Errorf("one person's containers are in two ranges")
		}
		ranges[spec.Person] = spec.Range
	}
	if len(ranges) != 2 || ranges[ada.id()] == ranges[grace.id()] {
		t.Errorf("ranges of users: %v, want one each and not the same", ranges)
	}
	// The fourth command went back to the first conversation's container.
	execs := r.cells.Execs()
	if execs[0].Name != execs[3].Name || execs[0].Name == execs[1].Name || execs[1].Name == execs[2].Name {
		t.Errorf("commands went to %q", []string{execs[0].Name, execs[1].Name, execs[2].Name, execs[3].Name})
	}
}

// The container goes when its conversation ends, and when it is deleted.
func TestEndingAConversationRemovesItsContainer(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	ended, deleted, kept := ada.newConversation(wren), ada.newConversation(wren), ada.newConversation(wren)
	for _, c := range []string{ended, deleted, kept} {
		r.model.Turns = shellTurn("true", "Done.")
		ada.say(c, "run it")
	}
	name := func(c string) string { return r.cells.Execs()[slices.Index([]string{ended, deleted, kept}, c)].Name }
	if len(r.cells.Containers()) != 3 {
		t.Fatal("three conversations did not make three containers")
	}

	ada.ok(ada.post("/api/conversations/"+ended+"/end", map[string]string{}))
	if _, ok := r.cells.Containers()[name(ended)]; ok {
		t.Error("an ended conversation still has its container")
	}
	ada.ok(ada.touch("conversation.delete", map[string]string{"id": deleted}))
	if _, ok := r.cells.Containers()[name(deleted)]; ok {
		t.Error("a deleted conversation still has its container")
	}
	if _, ok := r.cells.Containers()[name(kept)]; !ok || len(r.cells.Containers()) != 1 {
		t.Error("ending one conversation removed another's container")
	}
}

// Taking containers back needs only the operator's session, stops what is
// running at once, and removes no file.
func TestTakingContainersBack(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, grace)
	c := grace.newConversation(grace.personaID("Hopper"))
	r.model.Turns = shellTurn("true", "Done.")
	grace.say(c, "run it")
	name := r.cells.Execs()[0].Name
	if !r.cells.Running(name) {
		t.Fatal("the container is not running after its command")
	}

	off := "/api/people/" + grace.id() + "/containers/off"
	if rp := grace.post(off, map[string]string{}); rp.status != http.StatusNotFound {
		t.Errorf("somebody who is not the operator took containers back: %d", rp.status)
	}
	ada.ok(ada.post(off, map[string]string{}))
	if r.cells.Running(name) {
		t.Error("the container went on running after containers were taken back")
	}
	if _, ok := r.cells.Containers()[name]; !ok {
		t.Error("taking containers back, which needs no passkey, removed a container and its files")
	}

	// The conversation that had a shell has none at its next message.
	r.model.Turns = shellTurn("id", "I have no shell now.")
	grace.say(c, "run id")
	if slices.Contains(lastOffered(r.model), "shell") || len(r.cells.Execs()) != 1 {
		t.Error("a shell was offered, or a command run, after containers were taken back")
	}
	// Ending the conversation still removes what it left.
	grace.ok(grace.post("/api/conversations/"+c+"/end", map[string]string{}))
	if len(r.cells.Containers()) != 0 {
		t.Error("the container of somebody whose containers were taken back was never removed")
	}

	// Given again, they have the range they had.
	r.give(ada, grace)
	c2 := grace.newConversation(grace.personaID("Hopper"))
	r.model.Turns = shellTurn("true", "Done.")
	grace.say(c2, "run it")
	for _, spec := range r.cells.Containers() {
		if spec.Range != 0 {
			t.Errorf("given again, Grace's range is %d, want the one she had", spec.Range)
		}
	}
}

// A disposable conversation has no tools, and a run of a task only a
// persona's own: neither has a shell, whoever its person is.
func TestNoShellWhereNothingIsKeptOrNobodyIsWatching(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")

	c := ada.newDisposable(wren)
	r.model.Turns = shellTurn("id", "I cannot.")
	ada.say(c, "run id")
	if len(lastOffered(r.model)) != 0 {
		t.Errorf("a disposable conversation was offered %v", lastOffered(r.model))
	}

	made := ada.ok(ada.touch("task.create", daily(wren, "Report the weather.")))
	r.model.Turns = shellTurn("id", "Nothing ran.")
	ada.ok(ada.post("/api/tasks/"+jsonInt(int64(made.m["id"].(float64)))+"/run", map[string]string{}))
	// A run is over when how it ended has been written down.
	waitFor(t, func() bool {
		runs, _ := ada.ok(ada.get("/api/tasks")).list("tasks")[0]["runs"].([]any)
		return len(runs) == 1 && runs[0].(map[string]any)["busy"] == false && runs[0].(map[string]any)["outcome"] != ""
	})
	if slices.Contains(lastOffered(r.model), "shell") {
		t.Error("a run of a task was offered a shell")
	}
	if n := len(r.cells.Execs()); n != 0 {
		t.Errorf("%d commands ran where no shell is given", n)
	}
}

// The account has room for so many people's ranges and no more.
func TestContainersRunOutOfRanges(t *testing.T) {
	r := newRig(t)
	r.cells.RangeCount = 1
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	if rp := ada.touch("containers.give", map[string]string{"person": grace.id()}); rp.status != http.StatusConflict {
		t.Errorf("a second person was given the only range: %d", rp.status)
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("it never happened")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
