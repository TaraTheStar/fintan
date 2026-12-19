// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/llmtest"
)

func modelNames(rp reply) string {
	var names []string
	for _, m := range rp.list("models") {
		names = append(names, m["name"].(string))
	}
	return strings.Join(names, ",")
}

func (b *browser) setModel(conversation, model string) reply {
	b.r.t.Helper()
	return b.post("/api/conversations/"+conversation+"/model", map[string]string{"model": model})
}

func (b *browser) modelOf(conversation string) string {
	b.r.t.Helper()
	m, _ := b.ok(b.get("/api/conversations/" + conversation)).obj("conversation")["model"].(string)
	return m
}

func asked(f *llmtest.Fake) int { return len(f.Requests) }

func TestAConversationIsAnsweredByTheModelItsPersonChose(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	c := ada.newConversation(ada.personaID("Wren"))

	r.model.Turns = []llmtest.Turn{{Text: "from the default"}}
	ada.say(c, "hello")
	if asked(r.model) != 1 || asked(r.second) != 0 {
		t.Fatalf("a new conversation must start on the default: default %d, second %d", asked(r.model), asked(r.second))
	}

	// The session alone changes it.
	ada.ok(ada.setModel(c, "second"))
	if got := ada.modelOf(c); got != "second" {
		t.Fatalf("model = %q", got)
	}
	r.second.Turns = []llmtest.Turn{{Text: "from the second"}}
	ada.say(c, "and now?")
	if asked(r.model) != 1 || asked(r.second) != 1 {
		t.Fatalf("the turn after the change went to the wrong model: default %d, second %d", asked(r.model), asked(r.second))
	}
	// The new model reads what was said before it.
	if last := r.second.Requests[0]; !strings.Contains(last[len(last)-2].Content+last[len(last)-1].Content, "and now?") || len(last) < 4 {
		t.Errorf("the second model was not given the conversation so far: %d messages", len(last))
	}

	// Each answer says which model wrote it.
	var wrote []string
	for _, m := range ada.ok(ada.get("/api/conversations/" + c)).list("messages") {
		if m["role"] == "assistant" {
			wrote = append(wrote, m["model"].(string))
		}
	}
	if strings.Join(wrote, ",") != "Scripted,second" {
		t.Errorf("answers were written by %v", wrote)
	}

	// The empty name is the default again.
	ada.ok(ada.setModel(c, ""))
	if got := ada.modelOf(c); got != "" {
		t.Errorf("model = %q, want the default", got)
	}
	if rp := ada.setModel(c, "nonesuch"); rp.status != http.StatusBadRequest {
		t.Errorf("an unlisted model was accepted: %d", rp.status)
	}
}

func TestARestrictedModelIsTheOperatorsToOffer(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Finch")
	graceID := grace.me().obj("person")["id"].(string)

	if got := modelNames(ada.me()); got != "scripted,second,kept" {
		t.Errorf("the operator is offered %s", got)
	}
	if got := modelNames(grace.me()); got != "scripted,second" {
		t.Errorf("somebody not offered the restricted model is shown %s", got)
	}
	c := grace.newConversation(grace.personaID("Finch"))
	if rp := grace.setModel(c, "kept"); rp.status != http.StatusBadRequest {
		t.Fatalf("a restricted model was taken without being offered: %d", rp.status)
	}
	// Refused in the words an unlisted model is refused in.
	if a, b := grace.setModel(c, "kept"), grace.setModel(c, "nonesuch"); string(a.raw) != string(b.raw) {
		t.Errorf("the refusal tells a restricted model from one that does not exist: %s / %s", a.raw, b.raw)
	}

	// Nobody offers it but the operator, and the operator only with a touch.
	offer := map[string]string{"person": graceID, "model": "kept"}
	if rp := grace.touch("model.offer", offer); rp.status != http.StatusForbidden {
		t.Errorf("somebody offered themselves a model: %d", rp.status)
	}
	if rp := ada.touch("model.offer", map[string]string{"person": graceID, "model": "second"}); rp.status != http.StatusBadRequest {
		t.Errorf("an open model was offered: %d", rp.status)
	}
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "model.offer", "params": offer}))
	if s := begin.str("summary"); !strings.Contains(s, "Grace") || !strings.Contains(s, "Kept back") {
		t.Errorf("the approval does not name who and what: %q", s)
	}
	ada.ok(ada.touch("model.offer", offer))

	if got := modelNames(grace.me()); got != "scripted,second,kept" {
		t.Errorf("after the offer she is shown %s", got)
	}
	grace.ok(grace.setModel(c, "kept"))
	r.kept.Turns = []llmtest.Turn{{Text: "from the kept one"}}
	grace.say(c, "hello")
	if asked(r.kept) != 1 {
		t.Fatalf("the offered model did not answer")
	}

	// The operator sees who holds what.
	people := ada.ok(ada.get("/api/people"))
	if len(people.list("restricted")) != 1 {
		t.Errorf("restricted = %v", people.m["restricted"])
	}
	for _, p := range people.list("people") {
		held, _ := p["models"].([]any)
		if want := map[string]int{"Ada": 0, "Grace": 1}[p["name"].(string)]; len(held) != want {
			t.Errorf("%s holds %v", p["name"], held)
		}
	}

	// Taking it back needs no touch, only the operator.
	withdraw := "/api/people/" + graceID + "/models/withdraw"
	if rp := grace.post(withdraw, map[string]string{"model": "kept"}); rp.status != http.StatusNotFound {
		t.Errorf("somebody else took a model back: %d", rp.status)
	}
	ada.ok(ada.post(withdraw, map[string]string{"model": "kept"}))
	if got := modelNames(grace.me()); got != "scripted,second" {
		t.Errorf("after it was taken back she is shown %s", got)
	}
	// Her conversation goes back to the default at its next turn.
	r.model.Turns = []llmtest.Turn{{Text: "from the default"}}
	before := asked(r.model)
	grace.say(c, "still there?")
	if asked(r.kept) != 1 || asked(r.model) != before+1 {
		t.Errorf("a model taken back went on answering: kept %d, default %d→%d", asked(r.kept), before, asked(r.model))
	}
	if got := grace.modelOf(c); got != "" {
		t.Errorf("the conversation still names %q", got)
	}
	// It is taken back as well while she is away and her key is put by.
	ada.ok(ada.touch("model.offer", offer))
	grace.home().Lock()
	ada.ok(ada.post(withdraw, map[string]string{"model": "kept"}))
}

func TestTheModelOfARunOrAFinishedConversationStays(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	c := ada.newConversation(ada.personaID("Wren"))
	ada.ok(ada.post("/api/conversations/"+c+"/end", map[string]any{}))
	if rp := ada.setModel(c, "second"); rp.status != http.StatusConflict {
		t.Errorf("a finished conversation changed model: %d", rp.status)
	}
}

func TestANarrowedDeviceChangesNoModelOutsideItsReach(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	work := ada.newPersona("Work", "")
	c := ada.newConversation(ada.personaID("Wren"))
	phone := r.addDevice(ada, "phone")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{work}}))
	if rp := phone.setModel(c, "second"); rp.status != http.StatusNotFound {
		t.Errorf("a device changed the model of a conversation it cannot see: %d", rp.status)
	}
	if rp := phone.touch("model.offer", map[string]string{"person": "x", "model": "kept"}); rp.status != http.StatusForbidden {
		t.Errorf("a narrowed device offered a model: %d", rp.status)
	}
}
