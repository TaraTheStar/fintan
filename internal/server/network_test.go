// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// tries makes the stand-in container answer "try <host>" by asking the
// broker for that host through its lease, as something running in a real
// one would through its forwarder, and printing the status it got.
func (r *rig) tries() {
	r.cells.Reply = func(name, command string) cell.Result {
		var out []string
		for _, host := range strings.Fields(strings.TrimPrefix(command, "try ")) {
			out = append(out, fmt.Sprintf("%s %d", host, r.cells.Try(name, host)))
		}
		return cell.Result{Output: strings.Join(out, "\n") + "\n"}
	}
}

// try has the persona run one command that tries hosts, and returns what
// the tool answered.
func (b *browser) try(conversation string, hosts ...string) string {
	b.r.t.Helper()
	b.r.model.Turns = shellTurn("try "+strings.Join(hosts, " "), "Done.")
	b.say(conversation, "go on")
	got := b.toolResults(conversation)
	return got[len(got)-1]
}

func (b *browser) network(conversation string) reply {
	b.r.t.Helper()
	return b.ok(b.get("/api/conversations/" + conversation + "/network"))
}

func hostNames(hs []map[string]any) string {
	var out []string
	for _, h := range hs {
		n := h["name"].(string)
		if h["tried"] == true {
			n += " (tried)"
		}
		if h["known"] == true {
			n += " (known)"
		}
		out = append(out, n)
	}
	return strings.Join(out, ", ")
}

func (b *browser) grant(conversation string, hosts ...string) reply {
	b.r.t.Helper()
	return b.touch("network.grant", map[string]any{"conversation": conversation, "hosts": hosts})
}

// A container starts with no network. What it tries is refused and shown
// to its person, whose touch, naming the host, is what opens it, for that
// conversation and no other.
func TestAContainerReachesOnlyWhatItsPersonApproved(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	c := ada.newConversation(wren)
	if ada.network(c).m["container"] != true {
		t.Fatal("the page is not told this conversation has a container")
	}

	got := ada.try(c, "pypi.org:443")
	if !strings.Contains(got, "pypi.org:443 403") {
		t.Fatalf("with nothing approved, the container got %q", got)
	}
	// The persona is told, in the box's words and in front of the
	// command's own, and its person is shown the host.
	if !strings.HasPrefix(got, "(the container tried pypi.org, which it has not been given") {
		t.Errorf("the persona was told %q", got)
	}
	n := ada.network(c)
	if hostNames(n.list("asked")) != "pypi.org (tried)" || len(n.list("granted")) != 0 || n.m["canGrant"] != true {
		t.Fatalf("the page is shown %v", n.m)
	}

	// The approval names the host and says it is new.
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "network.grant",
		"params": map[string]any{"conversation": c, "hosts": []string{"pypi.org:443", "files.pythonhosted.org"}}}))
	sum := begin.str("summary")
	for _, want := range []string{"pypi.org, files.pythonhosted.org", `"Wren"`, "You have not approved any of them before", "can send anything in the container"} {
		if !strings.Contains(sum, want) {
			t.Errorf("the approval does not say %q: %q", want, sum)
		}
	}
	// Beginning opens nothing.
	if got := ada.try(c, "pypi.org:443"); !strings.Contains(got, "403") {
		t.Fatalf("beginning an approval opened the host: %q", got)
	}

	ada.ok(ada.grant(c, "pypi.org:443", "files.pythonhosted.org"))
	got = ada.try(c, "pypi.org:443", "files.pythonhosted.org:443", "evil.example:443", "pypi.org:80")
	for _, want := range []string{"pypi.org:443 200", "files.pythonhosted.org:443 200", "evil.example:443 403", "pypi.org:80 403"} {
		if !strings.Contains(got, want) {
			t.Errorf("after the approval, want %q in %q", want, got)
		}
	}
	n = ada.network(c)
	if hostNames(n.list("granted")) != "files.pythonhosted.org, pypi.org" || hostNames(n.list("asked")) != "evil.example (tried), pypi.org:80 (tried)" {
		t.Errorf("granted %q, waiting %q", hostNames(n.list("granted")), hostNames(n.list("asked")))
	}

	// Another conversation, with the same persona, starts with nothing. A
	// host approved before still takes a touch, and the approval says it is
	// one.
	next := ada.newConversation(wren)
	if got := ada.try(next, "pypi.org:443", "evil.example:443"); !strings.Contains(got, "pypi.org:443 403") {
		t.Fatalf("a new conversation reached a host approved in another: %q", got)
	}
	if got := hostNames(ada.network(next).list("asked")); got != "pypi.org (tried) (known), evil.example (tried)" {
		t.Errorf("in the next conversation the page is shown %q", got)
	}
	begin = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "network.grant",
		"params": map[string]any{"conversation": next, "hosts": []string{"pypi.org:443", "evil.example:443"}}}))
	if sum := begin.str("summary"); !strings.Contains(sum, "New to you: evil.example.") {
		t.Errorf("the approval does not single out the host that is new: %q", sum)
	}
	ada.ok(ada.grant(next, "pypi.org"))
	if got := ada.try(next, "pypi.org:443", "evil.example:443"); !strings.Contains(got, "pypi.org:443 200") || !strings.Contains(got, "evil.example:443 403") {
		t.Errorf("after approving one of two: %q", got)
	}

	// The operator's log names no host a person's container tried or was
	// given.
	for _, host := range []string{"pypi.org", "pythonhosted", "evil.example"} {
		if strings.Contains(r.logs.String(), host) {
			t.Errorf("the box's log names %s", host)
		}
	}
}

// Declining and taking back need only a session, and a host taken back is
// refused at once.
func TestHostsAreDeclinedAndTakenBackWithoutATouch(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))
	ada.try(c, "pypi.org:443", "evil.example:443")

	n := ada.ok(ada.post("/api/conversations/"+c+"/network/decline", map[string]any{"hosts": []string{"evil.example:443"}}))
	if hostNames(n.list("asked")) != "pypi.org (tried)" {
		t.Errorf("after declining one: %q", hostNames(n.list("asked")))
	}
	ada.ok(ada.grant(c, "pypi.org:443"))
	if got := ada.try(c, "pypi.org:443"); !strings.Contains(got, "200") {
		t.Fatal(got)
	}
	n = ada.ok(ada.post("/api/conversations/"+c+"/network/withdraw", map[string]any{"host": "pypi.org:443"}))
	if len(n.list("granted")) != 0 {
		t.Errorf("after taking it back: %v", n.m["granted"])
	}
	if got := ada.try(c, "pypi.org:443"); !strings.Contains(got, "403") {
		t.Errorf("a host taken back was still reached: %q", got)
	}

	// It is still remembered, until its person forgets it.
	if got := hostNames(ada.ok(ada.get("/api/hosts")).list("hosts")); got != "pypi.org" {
		t.Errorf("remembered: %q", got)
	}
	ada.ok(ada.post("/api/hosts/forget", map[string]any{"host": "pypi.org:443"}))
	if got := ada.ok(ada.get("/api/hosts")).list("hosts"); len(got) != 0 {
		t.Errorf("after forgetting: %v", got)
	}
	if got := hostNames(ada.network(c).list("asked")); got != "pypi.org (tried)" {
		t.Errorf("a forgotten host is shown as %q", got)
	}
}

// Who may grant: the conversation's own person, from a device that reaches
// all of their personas, while the conversation is open.
func TestWhoMayGrantAHost(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, grace)
	c := grace.newConversation(grace.personaID("Hopper"))
	grace.try(c, "pypi.org:443")

	// Not the operator, who is not shown it either.
	if rp := ada.grant(c, "pypi.org:443"); rp.status != http.StatusNotFound {
		t.Errorf("the operator granted a host to somebody else's container: %d", rp.status)
	}
	if rp := ada.get("/api/conversations/" + c + "/network"); rp.status != http.StatusNotFound {
		t.Errorf("the operator read what somebody else's container asked for: %d", rp.status)
	}

	// Not a device limited to some personas, even one that reaches this
	// conversation. It sees what is granted and is told it cannot add.
	phone := r.addDevice(grace, "phone")
	grace.ok(grace.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{grace.personaID("Hopper")}}))
	if rp := phone.grant(c, "pypi.org:443"); rp.status != http.StatusForbidden {
		t.Errorf("a limited device widened what a container reaches: %d", rp.status)
	}
	if phone.network(c).m["canGrant"] != false {
		t.Error("a limited device is told it can grant")
	}
	if rp := phone.get("/api/hosts"); rp.status != http.StatusNotFound {
		t.Errorf("a limited device was shown every host its person has approved: %d", rp.status)
	}
	if got := grace.try(c, "pypi.org:443"); !strings.Contains(got, "403") {
		t.Fatalf("a refused approval opened the host: %q", got)
	}

	// What is not one host is refused before a passkey is asked for.
	for _, hosts := range [][]string{{}, {"*.pypi.org"}, {"pypi.org/simple"}, {"http://pypi.org"}, {"a b"}} {
		rp := grace.post("/api/touch/begin", map[string]any{"action": "network.grant", "params": map[string]any{"conversation": c, "hosts": hosts}})
		if rp.status/100 == 2 {
			t.Errorf("an approval was offered for %q", hosts)
		}
	}

	// Not a conversation with no container: a disposable one, one that has
	// ended, or one whose person's containers were taken back.
	d := grace.newDisposable(grace.personaID("Hopper"))
	if rp := grace.grant(d, "pypi.org"); rp.status != http.StatusBadRequest {
		t.Errorf("a disposable conversation was given a host: %d", rp.status)
	}
	ada.ok(ada.post("/api/people/"+grace.id()+"/containers/off", map[string]string{}))
	if rp := grace.grant(c, "pypi.org"); rp.status != http.StatusBadRequest {
		t.Errorf("a host was granted to somebody with no containers: %d", rp.status)
	}
	r.give(ada, grace)
	grace.ok(grace.grant(c, "pypi.org"))
	grace.ok(grace.post("/api/conversations/"+c+"/end", map[string]string{}))
	if rp := grace.grant(c, "files.pythonhosted.org"); rp.status != http.StatusConflict {
		t.Errorf("an ended conversation was given a host: %d", rp.status)
	}
}

// The home network is refused whatever a person approves, and they are not
// asked to approve what no approval opens.
func TestTheHomeNetworkIsNotAPersonsToOpen(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))
	ada.ok(ada.grant(c, "nas.home"))
	got := ada.try(c, "nas.home:443")
	if !strings.Contains(got, "nas.home:443 403") {
		t.Fatalf("an approved host on the home network: %q", got)
	}
	if !strings.Contains(got, "(the container tried nas.home, which is on the home network or this machine") {
		t.Errorf("the persona was told %q", got)
	}
	if asked := ada.network(c).list("asked"); len(asked) != 0 {
		t.Errorf("the person is asked to approve %v again", asked)
	}
}

// A persona asks for what a job needs before it starts. Asking opens
// nothing.
func TestAPersonaAsksForHosts(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))

	r.model.Turns = []llmtest.Turn{
		{ToolCalls: call("ask_network", `{"hosts":["pypi.org","files.pythonhosted.org","*.evil.example"]}`)},
		{Text: "I have asked for the package index."},
	}
	ada.say(c, "install requests")
	if !strings.Contains(strings.Join(r.model.Offered[0], " "), "ask_network") {
		t.Fatal("a conversation with a container was not offered ask_network")
	}
	got := ada.toolResults(c)[0]
	for _, want := range []string{"may reach nothing yet", "Waiting for your person to approve in the page: pypi.org, files.pythonhosted.org", "Not asked for:", "*.evil.example"} {
		if !strings.Contains(got, want) {
			t.Errorf("the persona was told %q, without %q", got, want)
		}
	}
	if got := hostNames(ada.network(c).list("asked")); got != "pypi.org, files.pythonhosted.org" {
		t.Errorf("the page is shown %q", got)
	}
	if got := ada.try(c, "pypi.org:443"); !strings.Contains(got, "403") {
		t.Fatalf("asking opened the host: %q", got)
	}

	ada.ok(ada.grant(c, "pypi.org", "files.pythonhosted.org"))
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("ask_network", `{}`)}, {Text: "Both are open."}}
	ada.say(c, "and now?")
	results := ada.toolResults(c)
	if got := results[len(results)-1]; !strings.Contains(got, "The container may reach: files.pythonhosted.org, pypi.org") {
		t.Errorf("after the approval the persona was told %q", got)
	}

	// Somebody without a container is not offered it, and a model that
	// calls it anyway files nothing.
	grace := r.invite(ada, "Grace", "Hopper")
	gc := grace.newConversation(grace.personaID("Hopper"))
	r.model.Turns = []llmtest.Turn{{ToolCalls: call("ask_network", `{"hosts":["evil.example"]}`)}, {Text: "No."}}
	grace.say(gc, "hello")
	if strings.Contains(strings.Join(lastOffered(r.model), " "), "ask_network") {
		t.Error("somebody with no container was offered ask_network")
	}
	if grace.network(gc).m["container"] != false {
		t.Error("the page is told somebody with no containers has one")
	}
	if asked := grace.network(gc).list("asked"); len(asked) != 0 {
		t.Errorf("hosts were filed for a conversation with no container: %v", asked)
	}
}

// A device limited to some personas cannot approve a host, and is not told
// which hosts its person approved before: that is said of every persona.
func TestANarrowedDeviceIsNotToldWhatWasApprovedBefore(t *testing.T) {
	r := newRig(t)
	r.tries()
	ada := r.first("Ada", "Wren")
	r.give(ada, ada)
	wren := ada.personaID("Wren")
	c := ada.newConversation(wren)
	ada.try(c, "pypi.org:443")
	ada.ok(ada.grant(c, "pypi.org:443"))
	next := ada.newConversation(wren)
	ada.try(next, "pypi.org:443")
	if got := hostNames(ada.network(next).list("asked")); got != "pypi.org (tried) (known)" {
		t.Fatalf("a whole device is shown %q", got)
	}
	laptop := r.addDevice(ada, "work laptop")
	ada.ok(ada.post("/api/devices/"+laptop.deviceID()+"/narrow", map[string]any{"personas": []string{wren}}))
	if got := hostNames(laptop.network(next).list("asked")); got != "pypi.org (tried)" {
		t.Errorf("a narrowed device is shown %q", got)
	}
}
