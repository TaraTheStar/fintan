// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/llmtest"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const tokenValue = "ghp_quagga-0123456789-token-value"

func (b *browser) addSecret(name, value string) reply {
	b.r.t.Helper()
	return b.touch("secret.add", map[string]string{"name": name, "value": value})
}

func (b *browser) secretNames() string {
	b.r.t.Helper()
	var names []string
	for _, x := range b.ok(b.get("/api/secrets")).list("secrets") {
		names = append(names, x["name"].(string))
	}
	return strings.Join(names, ",")
}

// runTaskLocked runs a task with its person away, as its schedule would,
// and waits for the run's container to be removed, which is the last thing
// a run does with it.
func (b *browser) runTaskLocked(id any) {
	b.r.t.Helper()
	before := len(b.r.cells.Removed())
	if err := b.home().RunTaskNow(int64(id.(float64))); err != nil {
		b.r.t.Fatal(err)
	}
	waitFor(b.r.t, func() bool { return len(b.r.cells.Removed()) > before })
}

// namesIn is the names of a list of secrets in an answer.
func namesIn(r reply, key string) string {
	var out []string
	for _, x := range r.list(key) {
		out = append(out, x["name"].(string))
	}
	return strings.Join(out, ",")
}

// nowhere fails the test if the value is in anything the box said, logged
// or wrote, other than where the test says it may be.
func (r *rig) nowhere(value string, allowedOnDisk bool) {
	r.t.Helper()
	if strings.Contains(r.logs.String(), value) {
		r.t.Error("the value is in the box's log")
	}
	for _, req := range r.model.Requests {
		for _, m := range req {
			if strings.Contains(m.Content, value) {
				r.t.Errorf("the value was sent to the model, in a %s message", m.Role)
			}
		}
	}
	if held := r.onDisk(value); len(held) != 0 && !allowedOnDisk {
		r.t.Errorf("the value is readable on disk in %v", held)
	}
}

// A secret is kept with a touch, listed by name, and its value is in no
// answer, no log and no file. It is its person's alone.
func TestASecretIsKeptWithATouchAndShownToNobody(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.grace(ada)
	wren := ada.personaID("Wren")

	// The approval names it and says how long it is, and does not show it.
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": map[string]string{"name": "GH_TOKEN", "value": tokenValue}}))
	if sum := begin.str("summary"); !strings.Contains(sum, "Keep the secret GH_TOKEN, 33 characters long") || !strings.Contains(sum, "sealed to your devices") {
		t.Errorf("the approval says %q", sum)
	}
	if strings.Contains(fmt.Sprint(begin.m), tokenValue) {
		t.Error("the approval shows the value")
	}
	if ada.secretNames() != "" {
		t.Error("beginning an approval kept the secret")
	}
	made := ada.ok(ada.addSecret("GH_TOKEN", tokenValue))
	if strings.Contains(fmt.Sprint(made.m), tokenValue) {
		t.Error("the answer to keeping it carries the value")
	}
	list := ada.ok(ada.get("/api/secrets"))
	if ada.secretNames() != "GH_TOKEN" || strings.Contains(fmt.Sprint(list.m), tokenValue) {
		t.Errorf("listed as %v", list.m)
	}
	r.nowhere(tokenValue, false)

	// Refused before a passkey is asked for.
	for name, p := range map[string]map[string]string{
		"a name with a space":  {"name": "GH TOKEN", "value": "v-enough"},
		"a name commands need": {"name": "PATH", "value": "v-enough"},
		"no value":             {"name": "EMPTY", "value": ""},
		"a value with a zero":  {"name": "ZERO", "value": "a\x00b"},
		"a value too long":     {"name": "LONG", "value": strings.Repeat("x", 17<<10)},
	} {
		if got := ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": p}).status; got != http.StatusBadRequest {
			t.Errorf("%s: %d", name, got)
		}
	}
	if rp := ada.addSecret("gh_token", "another-value"); rp.status != http.StatusBadRequest {
		t.Errorf("a second secret of the same name: %d", rp.status)
	}

	// Nobody else's, the operator's included; and not a limited device's.
	if got := grace.secretNames(); got != "" {
		t.Errorf("somebody else sees %q", got)
	}
	if rp := grace.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}); rp.status != http.StatusNotFound {
		t.Errorf("somebody else removing it: %d", rp.status)
	}
	phone := r.addDevice(ada, "phone")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{wren}}))
	if rp := phone.get("/api/secrets"); rp.status != http.StatusForbidden {
		t.Errorf("a limited device listing secrets: %d", rp.status)
	}
	if rp := phone.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": map[string]string{"name": "X", "value": "v-enough"}}); rp.status != http.StatusForbidden {
		t.Errorf("a limited device keeping a secret: %d", rp.status)
	}
	if rp := phone.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}); rp.status != http.StatusForbidden {
		t.Errorf("a limited device removing a secret: %d", rp.status)
	}

	// Removing takes a session and no passkey.
	ada.ok(ada.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}))
	if ada.secretNames() != "" {
		t.Error("a removed secret is still listed")
	}
	if rp := ada.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}); rp.status != http.StatusNotFound {
		t.Errorf("removing one that is gone: %d", rp.status)
	}
	r.nowhere(tokenValue, false)
}

// A conversation's container is handed a secret only by a touch that says
// the persona can read it. Each command then has it as a variable, what a
// command prints has it cut out, and it is taken back with a session.
func TestAConversationIsHandedASecretByATouch(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	grace := r.grace(ada)
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	ada.ok(ada.addSecret("GH_TOKEN", tokenValue))
	ada.ok(ada.addSecret("OTHER", "another-value-entirely"))
	c := ada.newConversation(wren)

	say := func(command string) string {
		t.Helper()
		r.model.Turns = shellTurn(command, "Done.")
		ada.say(c, "go on")
		got := ada.toolResults(c)
		return got[len(got)-1]
	}
	// Before anything is handed over, a command has none of it.
	if got := say("echo token=$GH_TOKEN"); !strings.Contains(got, "ran: echo token=$GH_TOKEN") {
		t.Errorf("before the touch a command printed %q", got)
	}
	n := ada.network(c)
	if namesIn(n, "secrets") != "" || namesIn(n, "otherSecrets") != "GH_TOKEN,OTHER" {
		t.Errorf("before the touch the page is told %v / %v", n.m["secrets"], n.m["otherSecrets"])
	}

	// The approval names the secret and the hosts, and says who can read
	// it.
	ada.ok(ada.grant(c, "github.com"))
	params := map[string]any{"conversation": c, "names": []string{"GH_TOKEN"}}
	sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.grant", "params": params})).str("summary")
	for _, want := range []string{`with "Wren" this secret as a variable: GH_TOKEN.`, `"Wren" can read it`, "can send it to any host the container reaches", "It reaches github.com now", "any host you approve later"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the approval does not say %q: %q", want, sum)
		}
	}
	// A session alone hands nothing over.
	for _, path := range []string{"/secrets", "/secrets/grant", "/network"} {
		ada.post("/api/conversations/"+c+path, params)
	}
	if got := say("echo token=$GH_TOKEN"); !strings.Contains(got, "token=$GH_TOKEN") {
		t.Errorf("without a touch a command printed %q", got)
	}
	// Refused: one that is not theirs to hand, somebody else's
	// conversation, a limited device.
	if rp := ada.touch("secret.grant", map[string]any{"conversation": c, "names": []string{"NOPE"}}); rp.status != http.StatusBadRequest {
		t.Errorf("handing over a secret that is not there: %d", rp.status)
	}
	if rp := grace.touch("secret.grant", params); rp.status != http.StatusNotFound {
		t.Errorf("somebody else handing it to this conversation: %d", rp.status)
	}

	ada.ok(ada.touch("secret.grant", params))
	got := say("echo token=$GH_TOKEN and $OTHER")
	if !strings.Contains(got, "ran: echo token=[secret GH_TOKEN] and $OTHER") {
		t.Errorf("after the touch a command printed %q", got)
	}
	execs := r.cells.Execs()
	if handed := execs[len(execs)-1].Handed; len(handed) != 1 || handed[0].Name != "GH_TOKEN" || handed[0].Value != tokenValue {
		t.Errorf("the command was handed %d variables", len(handed))
	}
	for _, e := range execs {
		if strings.Contains(strings.Join(e.Env, " ")+e.Command, tokenValue) {
			t.Error("the value is in a command's arguments")
		}
	}
	// The persona is told which variables it has, and nothing of a secret
	// it was not handed.
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("ask_network", `{"hosts":[]}`)}, {Text: "Done."}}
	ada.say(c, "what do you have")
	results := ada.toolResults(c)
	if told := results[len(results)-1]; !strings.Contains(told, "handed these secrets of your person's as variables: $GH_TOKEN.") || strings.Contains(told, "OTHER") {
		t.Errorf("the persona is told %q", told)
	}
	if n := ada.network(c); namesIn(n, "secrets") != "GH_TOKEN" || namesIn(n, "otherSecrets") != "OTHER" {
		t.Errorf("the page is told %v / %v", n.m["secrets"], n.m["otherSecrets"])
	}
	r.nowhere(tokenValue, false)

	// Another conversation of the same person has none of it.
	c2 := ada.newConversation(wren)
	r.model.Turns = shellTurn("echo token=$GH_TOKEN", "Done.")
	ada.say(c2, "go on")
	if got := ada.toolResults(c2); !strings.Contains(got[len(got)-1], "token=$GH_TOKEN") {
		t.Errorf("another conversation's command printed %q", got[len(got)-1])
	}

	// Taken back with a session, from the next command on.
	ada.ok(ada.post("/api/conversations/"+c+"/secrets/withdraw", map[string]string{"name": "GH_TOKEN"}))
	if got := say("echo token=$GH_TOKEN"); !strings.Contains(got, "token=$GH_TOKEN") {
		t.Errorf("after it was taken back a command printed %q", got)
	}
	// Removing a secret takes it from every conversation it was handed to.
	ada.ok(ada.touch("secret.grant", params))
	ada.ok(ada.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}))
	if got := say("echo token=$GH_TOKEN"); !strings.Contains(got, "token=$GH_TOKEN") {
		t.Errorf("after the secret was removed a command printed %q", got)
	}
	r.nowhere(tokenValue, false)
}

// A task is handed a secret by the approval that names it, which leaves
// the task a copy the box reads with nobody there. Removing the secret
// stops the task running anything.
func TestATaskIsHandedASecretByItsApproval(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	ada.ok(ada.addSecret("GH_TOKEN", tokenValue))
	ada.ok(ada.addSecret("UNUSED", "never-handed-to-anything"))

	params := scriptTask(wren, "login with $GH_TOKEN\n", "github.com")
	params["secrets"] = []string{"GH_TOKEN"}
	sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": params})).str("summary")
	for _, want := range []string{"Each run is handed this secret as a variable: GH_TOKEN.", "The box keeps a copy of it for this task, which it can read with nobody there",
		"The script can send what it is handed to any host the container reaches"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the approval does not say %q: %q", want, sum)
		}
	}
	if len(r.onDisk(tokenValue)) != 0 {
		t.Error("beginning an approval left a readable copy")
	}
	// A shell task's approval says the persona can read it.
	shell := map[string]any{"persona": wren, "name": "Mirror", "prompt": "Push the mirror.", "every": "6h", "code": "shell", "hosts": []string{"github.com"}, "secrets": []string{"GH_TOKEN"}}
	if sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": shell})).str("summary"); !strings.Contains(sum, `"Wren" can read what it is handed, and something it reads during a run can have it send that to any host the container reaches`) {
		t.Errorf("a shell task's approval says %q", sum)
	}
	// Refused: a secret that is not there, and one for a task with no code.
	bad := scriptTask(wren, "true\n")
	bad["secrets"] = []string{"NOPE"}
	if rp := ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": bad}); rp.status != http.StatusBadRequest {
		t.Errorf("a task naming a secret that is not there: %d", rp.status)
	}
	plain := daily(wren, "Check the page.")
	plain["secrets"] = []string{"GH_TOKEN"}
	if rp := ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": plain}); rp.status != http.StatusBadRequest {
		t.Errorf("a task that runs no code given a secret: %d", rp.status)
	}

	made := ada.ok(ada.touch("task.create", params))
	if task := ada.ok(ada.get("/api/tasks")).list("tasks")[0]; fmt.Sprint(task["secrets"]) != "[GH_TOKEN]" || task["missing"] != nil {
		t.Errorf("the task is listed with %v, missing %v", task["secrets"], task["missing"])
	}
	if got := ada.ok(ada.get("/api/secrets")).list("secrets"); fmt.Sprint(got[0]["tasks"]) != "[Releases]" || fmt.Sprint(got[1]["tasks"]) != "[]" {
		t.Errorf("the secrets page says which tasks hold a copy: %v", got)
	}

	// With nobody there, the run is handed it; the model is not.
	ada.home().Lock()
	r.model.Turns = []llmtest.Turn{{Text: "Signed in."}}
	ada.runTaskLocked(made.m["id"])
	execs := r.cells.Execs()
	if handed := execs[len(execs)-1].Handed; len(handed) != 1 || handed[0].Value != tokenValue {
		t.Fatalf("the run's script was handed %d variables", len(handed))
	}
	last := r.model.Requests[len(r.model.Requests)-1]
	var shown string
	for _, m := range last {
		if m.Role == "user" {
			shown = m.Content
		}
	}
	if !strings.Contains(shown, "ran: login with [secret GH_TOKEN]") {
		t.Errorf("the model was shown %q", shown)
	}
	// The stated cost: the task's copy is readable on disk, and only it.
	r.nowhere(tokenValue, true)
	if len(r.onDisk(tokenValue)) == 0 {
		t.Error("the task's copy is not where the box can read it")
	}
	r.nowhere("never-handed-to-anything", false)
	ada.ok(ada.unlock())

	// The secret removed: nothing readable is left, the next run runs
	// nothing and says why, and the task cannot be set going until it is
	// changed.
	ada.ok(ada.post("/api/secrets/remove", map[string]string{"name": "GH_TOKEN"}))
	r.nowhere(tokenValue, false)
	before := len(r.cells.Execs())
	r.model.Turns = []llmtest.Turn{{Text: "It could not run."}}
	ada.runTask(made.m["id"])
	if len(r.cells.Execs()) != before {
		t.Error("a task that had lost its secret ran something")
	}
	last = r.model.Requests[len(r.model.Requests)-1]
	if told := last[len(last)-2].Content + last[len(last)-1].Content; !strings.Contains(told, "it was to be handed GH_TOKEN, which has been removed since") {
		t.Errorf("the run was told %q", told)
	}
	task := ada.ok(ada.get("/api/tasks")).list("tasks")[0]
	if fmt.Sprint(task["missing"]) != "[GH_TOKEN]" {
		t.Errorf("the task does not say what it lacks: %v", task)
	}
	id := jsonInt(int64(made.m["id"].(float64)))
	ada.ok(ada.post("/api/tasks/"+id+"/pause", map[string]string{}))
	if rp := ada.post("/api/touch/begin", map[string]any{"action": "task.resume", "params": map[string]any{"id": made.m["id"]}}); rp.status != http.StatusBadRequest || !strings.Contains(rp.str("error"), "removed since") {
		t.Errorf("setting going a task that lacks a secret: %d %v", rp.status, rp.m)
	}
	// Changed to do without, it runs again.
	edit := scriptTask(wren, "true\n")
	edit["id"] = made.m["id"]
	delete(edit, "persona")
	ada.ok(ada.touch("task.edit", edit))
	if task := ada.ok(ada.get("/api/tasks")).list("tasks")[0]; task["secrets"] != nil || task["missing"] != nil {
		t.Errorf("after the change the task is listed with %v, missing %v", task["secrets"], task["missing"])
	}
}

// A login is used for a container that never holds it. Giving a
// conversation one takes a touch that says where it signs in and what that
// lets code do; the box adds it to what the container sends that host, for
// as long as its person is there and has not taken it back.
func TestALoginIsUsedAndNeverHeld(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	const value = "ghp_quagga-login-0123456789"
	login := map[string]string{"name": "GH", "kind": "login", "host": "example.com", "scheme": "bearer", "value": value}

	sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": login})).str("summary")
	for _, want := range []string{"Keep the login GH for example.com, sent as a token, 27 characters long", "to that host and no other", "no container ever holds it"} {
		if !strings.Contains(sum, want) {
			t.Errorf("keeping it does not say %q: %q", want, sum)
		}
	}
	basic := map[string]string{"name": "GIT", "kind": "login", "host": "git.example", "scheme": "basic", "who": "ada", "value": value}
	if sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": basic})).str("summary"); !strings.Contains(sum, `for git.example, sent as the password of "ada"`) {
		t.Errorf("a password's approval says %q", sum)
	}
	if rp := ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": map[string]string{"name": "X", "kind": "login", "scheme": "bearer", "value": value}}); rp.status != http.StatusBadRequest {
		t.Errorf("a login for nowhere: %d", rp.status)
	}
	ada.ok(ada.touch("secret.add", login))
	if x := ada.ok(ada.get("/api/secrets")).list("secrets")[0]; x["kind"] != "login" || x["host"] != "example.com" || x["how"] != "as a token" {
		t.Errorf("listed as %v", x)
	}

	c := ada.newConversation(wren)
	params := map[string]any{"conversation": c, "names": []string{"GH"}}
	sum = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.grant", "params": params})).str("summary")
	for _, want := range []string{"sign in as you at example.com with GH", "can act as you at that host and is never given the login", "a host that repeats what it is sent would show it", "the box reads what the container and that host send each other"} {
		if !strings.Contains(sum, want) {
			t.Errorf("giving it does not say %q: %q", want, sum)
		}
	}
	ada.ok(ada.touch("secret.grant", params))

	// Nobody approved example.com as a host: the login brings its own.
	r.model.Turns = shellTurn("echo go", "Done.")
	ada.say(c, "go on")
	var name string
	for n := range r.cells.Containers() {
		name = n
	}
	status, body, err := r.cells.Fetch(name, "example.com", "/")
	if err != nil || status != http.StatusOK || body != "signed in" {
		t.Fatalf("from the container: %d %q %v", status, body, err)
	}
	if sent := r.host.asked(); len(sent) != 1 || sent[0] != "Bearer "+value {
		t.Errorf("the host was sent %q", sent)
	}
	execs := r.cells.Execs()
	for _, e := range execs {
		if len(e.Handed) != 0 || strings.Contains(e.Command+strings.Join(e.Env, " "), value) {
			t.Error("the container was handed a login")
		}
	}
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("ask_network", `{"hosts":[]}`)}, {Text: "Done."}}
	ada.say(c, "what do you have")
	results := ada.toolResults(c)
	if told := results[len(results)-1]; !strings.Contains(told, "signed in to example.com as your person") || strings.Contains(told, "$GH") {
		t.Errorf("the persona is told %q", told)
	}

	// With its person away the container still runs, and the login does
	// not open.
	ada.home().Lock()
	if status, body, err := r.cells.Fetch(name, "example.com", "/"); status != http.StatusServiceUnavailable {
		t.Errorf("with its person away: %d %q %v", status, body, err)
	}
	ada.ok(ada.unlock())
	if status, _, _ := r.cells.Fetch(name, "example.com", "/"); status != http.StatusOK {
		t.Errorf("with its person back: %d", status)
	}
	before := len(r.host.asked())

	// Taken back, at once and with no command: the host is not one the
	// container reaches at all.
	ada.ok(ada.post("/api/conversations/"+c+"/secrets/withdraw", map[string]string{"name": "GH"}))
	if status, _, _ := r.cells.Fetch(name, "example.com", "/"); status != http.StatusForbidden {
		t.Errorf("after it was taken back: %d", status)
	}
	if len(r.host.asked()) != before {
		t.Error("the host was reached with a login that was taken back, or with its person away")
	}
	r.nowhere(value, false)

	// Two logins for one host cannot be given together.
	ada.ok(ada.touch("secret.add", map[string]string{"name": "GH_WORK", "kind": "login", "host": "example.com", "scheme": "bearer", "value": "another-token-1"}))
	if rp := ada.post("/api/touch/begin", map[string]any{"action": "secret.grant", "params": map[string]any{"conversation": c, "names": []string{"GH", "GH_WORK"}}}); rp.status != http.StatusBadRequest {
		t.Errorf("two logins for one host: %d", rp.status)
	}

	// A task is signed in by its approval, which names the host among
	// those it reaches though nobody listed it.
	task := map[string]any{"persona": wren, "name": "Mirror", "prompt": "Push the mirror.", "every": "6h", "code": "shell", "secrets": []string{"GH"}}
	sum = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": task})).str("summary")
	for _, want := range []string{"reaches these and nothing else, and can send them anything in it: example.com.", "Each run is signed in as you at example.com with GH.", "The box keeps a copy of it for this task"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the task's approval does not say %q: %q", want, sum)
		}
	}
	made := ada.ok(ada.touch("task.create", task))
	var fetched []int
	reply := r.cells.Reply
	r.cells.Reply = func(name, command string) cell.Result {
		status, _, _ := r.cells.Fetch(name, "example.com", "/from-a-run")
		fetched = append(fetched, status)
		return reply(name, command)
	}
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("shell", `{"command":"echo push"}`)}, {Text: "Pushed."}}
	before = len(r.host.asked())
	ada.home().Lock()
	ada.runTaskLocked(made.m["id"])
	ada.ok(ada.unlock())
	if sent := r.host.asked(); len(fetched) != 1 || fetched[0] != http.StatusOK || len(sent) != before+1 || sent[before] != "Bearer "+value {
		t.Errorf("a run with nobody there: fetched %v, the host was sent %d more", fetched, len(sent)-before)
	}
	sys := r.model.Requests[len(r.model.Requests)-1][0].Content
	if !strings.Contains(sys, "signed in to example.com as your person") || !strings.Contains(sys, "It reaches only these hosts") {
		t.Error("the run's persona was not told where it is signed in")
	}
}

// A client certificate is a login like another: its approval says whose it
// is and until when, the host is shown it, and its key is nowhere.
func TestAClientCertificateIsPresentedAndNeverHeld(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(24 * time.Hour)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ada-laptop"}, NotBefore: until.Add(-48 * time.Hour), NotAfter: until}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	private := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	draft := map[string]string{"name": "CERT", "kind": "login", "host": "example.com", "scheme": "certificate",
		"value": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + private}
	sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": draft})).str("summary")
	for _, want := range []string{`a client certificate for "CN=ada-laptop", good until ` + until.UTC().Format("2 January 2006"), "no container ever holds it or its key"} {
		if !strings.Contains(sum, want) {
			t.Errorf("keeping it does not say %q: %q", want, sum)
		}
	}
	ada.ok(ada.touch("secret.add", draft))
	c := ada.newConversation(ada.personaID("Wren"))
	ada.ok(ada.touch("secret.grant", map[string]any{"conversation": c, "names": []string{"CERT"}}))
	r.model.Turns = shellTurn("echo go", "Done.")
	ada.say(c, "go on")
	var name string
	for n := range r.cells.Containers() {
		name = n
	}
	if status, _, err := r.cells.Fetch(name, "example.com", "/"); status != http.StatusOK {
		t.Fatalf("from the container: %d %v", status, err)
	}
	r.host.mu.Lock()
	certs, sent := fmt.Sprint(r.host.certs), fmt.Sprint(r.host.sent)
	r.host.mu.Unlock()
	if certs != "[ada-laptop]" || sent != "[]" {
		t.Errorf("the host was shown %s and sent %s", certs, sent)
	}
	ada.home().Lock()
	if status, _, _ := r.cells.Fetch(name, "example.com", "/"); status != http.StatusServiceUnavailable {
		t.Errorf("with its person away: %d", status)
	}
	// A line from the middle of the key, as no store or log would break it.
	r.nowhere(strings.Split(private, "\n")[1], false)
}

// An SSH key is made by the box. Its approval names the key the host must
// show, its page the public half, and a container signs in with it for as
// long as its person is there and has not taken it back.
func TestAnSSHKeyIsMadeAndNeverHeld(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	if rp := ada.post("/api/secrets/host-key", map[string]string{"host": "git.example"}); rp.status != http.StatusBadRequest {
		t.Errorf("somebody with no containers asked a host for its key: %d", rp.status)
	}
	r.give(ada, ada)
	if rp := ada.post("/api/secrets/host-key", map[string]string{"host": "nowhere.example"}); rp.status != http.StatusBadRequest || strings.Contains(fmt.Sprint(rp.m), "no route") {
		t.Errorf("a host that does not answer: %d %v", rp.status, rp.m)
	}
	found := ada.ok(ada.post("/api/secrets/host-key", map[string]string{"host": "Git.example"}))
	print := ssh.FingerprintSHA256(r.host.sshKey.PublicKey())
	if found.str("host") != "git.example:22" || found.str("fingerprint") != print {
		t.Fatalf("the host answered %v", found.m)
	}
	draft := map[string]string{"name": "GIT", "kind": "ssh", "host": "git.example", "who": "git", "hostKey": found.str("hostKey")}
	sum := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.add", "params": draft})).str("summary")
	for _, want := range []string{"make an SSH key named GIT, to sign in as git@git.example", print, "private half never leaves the box"} {
		if !strings.Contains(sum, want) {
			t.Errorf("making it does not say %q: %q", want, sum)
		}
	}
	public := ada.ok(ada.touch("secret.add", draft)).str("public")
	x := ada.ok(ada.get("/api/secrets")).list("secrets")[0]
	if public == "" || x["public"] != public || x["kind"] != "ssh" || x["host"] != "git@git.example" || x["hostKey"] != print {
		t.Errorf("listed as %v", x)
	}

	c := ada.newConversation(ada.personaID("Wren"))
	grant := map[string]any{"conversation": c, "names": []string{"GIT"}}
	sum = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "secret.grant", "params": grant})).str("summary")
	if !strings.Contains(sum, "sign in over SSH as git@git.example with GIT") || !strings.Contains(sum, "can use it nowhere else") || strings.Contains(sum, "the box reads") {
		t.Errorf("giving it says %q", sum)
	}
	ada.ok(ada.touch("secret.grant", grant))
	r.model.Turns = shellTurn("echo go", "Done.")
	ada.say(c, "go on")
	var name string
	for n := range r.cells.Containers() {
		name = n
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(public))
	if err != nil {
		t.Fatal(err)
	}
	// signs asks the agent as ssh does: it shows the host, then asks for a
	// sign-in to it.
	signs := func() error {
		conn, err := net.Dial("unix", r.cells.Agent(name))
		if err != nil {
			return err
		}
		defer conn.Close()
		a := agent.NewClient(conn)
		session := []byte("a-session-of-the-test")
		proof, _ := r.host.sshKey.Sign(rand.Reader, session)
		if _, err := a.Extension("session-bind@openssh.com", ssh.Marshal(struct {
			Host, Session, Signature []byte
			Forwarding               bool
		}{r.host.sshKey.PublicKey().Marshal(), session, ssh.Marshal(proof), false})); err != nil {
			return err
		}
		data := ssh.Marshal(struct {
			Session               []byte
			Type                  byte
			User, Service, Method string
			Signed                bool
			Algo                  string
			Key                   []byte
		}{session, 50, "git", "ssh-connection", "publickey", true, key.Type(), key.Marshal()})
		sig, err := a.Sign(key, data)
		if err != nil {
			return err
		}
		return key.Verify(data, sig)
	}
	if err := signs(); err != nil {
		t.Errorf("from the container: %v", err)
	}
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("ask_network", `{"hosts":[]}`)}, {Text: "Done."}}
	ada.say(c, "what do you have")
	results := ada.toolResults(c)
	if told := results[len(results)-1]; !strings.Contains(told, "signed in over SSH as git@git.example") {
		t.Errorf("the persona is told %q", told)
	}
	ada.home().Lock()
	if signs() == nil {
		t.Error("signed with its person away")
	}
	ada.ok(ada.unlock())
	if err := signs(); err != nil {
		t.Errorf("with its person back: %v", err)
	}
	ada.ok(ada.post("/api/conversations/"+c+"/secrets/withdraw", map[string]string{"name": "GIT"}))
	if signs() == nil {
		t.Error("signed after it was taken back")
	}
	r.nowhere("OPENSSH PRIVATE KEY", false)

	task := map[string]any{"persona": ada.personaID("Wren"), "name": "Mirror", "prompt": "Push the mirror.", "every": "6h", "code": "shell", "secrets": []string{"GIT"}}
	sum = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": task})).str("summary")
	for _, want := range []string{"nothing else, and can send them anything in it: git.example:22.", "Each run is signed in over SSH as git@git.example with GIT.", "The box keeps a copy of it"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the task's approval does not say %q: %q", want, sum)
		}
	}
	made := ada.ok(ada.touch("task.create", task))
	var during []error
	reply := r.cells.Reply
	r.cells.Reply = func(n, command string) cell.Result {
		name = n
		during = append(during, signs())
		return reply(n, command)
	}
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("shell", `{"command":"echo push"}`)}, {Text: "Pushed."}}
	ada.home().Lock()
	ada.runTaskLocked(made.m["id"])
	if len(during) != 1 || during[0] != nil {
		t.Errorf("a run with nobody there: %v", during)
	}
}

// An approval that names something by id is refused when what the id names
// reads differently by the time of the touch: a conversation renamed, or a
// secret's name given to another login.
func TestATouchIsRefusedWhenWhatWasShownHasChanged(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	c := ada.newConversation(wren)
	ada.ok(ada.post("/api/conversations/"+c+"/title", map[string]string{"title": "Shopping"}))

	begin := func(action string, params any) reply {
		t.Helper()
		return ada.ok(ada.post("/api/touch/begin", map[string]any{"action": action, "params": params}))
	}
	finish := func(b reply) reply { t.Helper(); return ada.post("/api/touch/finish", ada.assertion(b)) }

	del := begin("conversation.delete", map[string]string{"id": c})
	ada.ok(ada.post("/api/conversations/"+c+"/title", map[string]string{"title": "Tax return"}))
	if rp := finish(del); rp.status != http.StatusConflict {
		t.Fatalf("deleting a conversation renamed since it was shown: %d %s", rp.status, rp.raw)
	}
	if rp := ada.get("/api/conversations/" + c); rp.status != http.StatusOK {
		t.Fatalf("the conversation is gone after a refused approval: %d", rp.status)
	}

	ada.ok(ada.addSecret("GH", tokenValue))
	grant := map[string]any{"conversation": c, "names": []string{"GH"}}
	give := begin("secret.grant", grant)
	ada.ok(ada.post("/api/secrets/remove", map[string]string{"name": "GH"}))
	ada.ok(ada.touch("secret.add", map[string]string{"name": "GH", "kind": "login", "host": "example.com", "scheme": "bearer", "value": tokenValue}))
	if rp := finish(give); rp.status != http.StatusConflict {
		t.Fatalf("handing over a secret whose name was given to a login since: %d %s", rp.status, rp.raw)
	}
	if n := namesIn(ada.network(c), "secrets"); n != "" {
		t.Fatalf("handed over %q after a refused approval", n)
	}

	// Unchanged, each goes through.
	ada.ok(finish(begin("secret.grant", grant)))
	ada.ok(finish(begin("conversation.delete", map[string]string{"id": c})))
}
