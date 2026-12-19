// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// A device whose passkey gives no secret keeps a key of its own, and the
// box wraps the data key under what that gives. Unlocking is still a touch.
// If the browser loses the key, the device waits for another to unlock and
// is then set going again by its next touch.
func TestADeviceWithNoSecretKeepsAKeyOfItsOwn(t *testing.T) {
	r := newRig(t)
	ada := r.browser()
	ada.key.NoPRF = true
	if rp := ada.ok(ada.join(r.setupToken(), "Ada", "Wren", "phone")); rp.m["locked"] != false {
		t.Fatalf("joined with a passkey that gives no secret: %s", rp.raw)
	}
	if d := ada.deviceNamed("phone"); d["unlocks"] != box.WrapDevice || d["prf"] != box.PRFNo {
		t.Fatalf("device = %v", d)
	}
	laptop := r.addDevice(ada, "laptop")
	if d := ada.deviceNamed("laptop"); d["unlocks"] != box.WrapPasskey {
		t.Fatalf("a passkey that gives a secret: %v", d)
	}

	ada.home().Lock()
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the device's own key did not unlock: %s", rp.raw)
	}

	// The browser's data for the site is cleared.
	ada.home().Lock()
	ada.loseDeviceKey()
	if rp := ada.ok(ada.unlock()); rp.str("lock") != daemon.LockOther {
		t.Fatalf("a device that lost its key unlocked: %s", rp.raw)
	}
	if rp := ada.get("/api/conversations"); rp.status != http.StatusLocked {
		t.Fatalf("and read something: %d", rp.status)
	}
	laptop.ok(laptop.unlock())
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("with another device unlocked: %s", rp.raw)
	}
	ada.home().Lock()
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("set going again, it did not unlock by itself: %s", rp.raw)
	}
}

// A passkey may begin giving a secret after its device has kept a key of
// its own, when a browser learns to. The device goes on unlocking, and
// from then on by its passkey.
func TestAPasskeyThatBeginsGivingASecret(t *testing.T) {
	r := newRig(t)
	ada := r.browser()
	ada.key.NoPRF = true
	ada.ok(ada.join(r.setupToken(), "Ada", "Wren", "phone"))
	ada.home().Lock()

	ada.key.NoPRF = false
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the key it kept no longer opens: %s", rp.raw)
	}
	if d := ada.deviceNamed("phone"); d["unlocks"] != box.WrapPasskey || d["browsers"] != float64(0) || d["prf"] != box.PRFYes {
		t.Fatalf("device = %v", d)
	}
	ada.home().Lock()
	ada.loseDeviceKey()
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the passkey alone did not unlock afterwards: %s", rp.raw)
	}
}

func recoveryOf(b *browser) map[string]any { return b.me().obj("recovery") }

// A recovery key is made with a touch, shown once, and opens nothing until
// it has been typed back.
func TestARecoveryKeyIsShownOnceAndConfirmed(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	if rec := recoveryOf(ada); rec["choice"] != "" || rec["pending"] != false {
		t.Fatalf("before choosing: %v", rec)
	}
	// A session alone chooses nothing.
	for _, path := range []string{"/api/recovery", "/api/recovery/choose", "/api/recovery/key"} {
		if rp := ada.post(path, map[string]string{"choice": "none"}); rp.status/100 == 2 {
			t.Fatalf("%s chose a way back in with no touch: %s", path, rp.raw)
		}
	}
	if rp := ada.post("/api/recovery/confirm", map[string]string{"key": "AAAA-AAAA"}); rp.status != http.StatusBadRequest {
		t.Fatalf("confirming with no key made: %d %s", rp.status, rp.raw)
	}

	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "recovery.choose", "params": map[string]string{"choice": "key"}}))
	if !strings.Contains(begin.str("summary"), "disk") {
		t.Fatalf("making a recovery key does not say what it is worth to somebody else: %q", begin.str("summary"))
	}
	words := ada.ok(ada.post("/api/touch/finish", ada.assertion(begin))).str("key")
	if len(strings.Split(words, "-")) != 8 {
		t.Fatalf("recovery key = %q", words)
	}
	if rec := recoveryOf(ada); rec["choice"] != "" || rec["pending"] != true {
		t.Fatalf("shown and not typed back: %v", rec)
	}
	if strings.Contains(r.logs.String(), words) {
		t.Fatal("the recovery key is in the log")
	}
	laptop, _ := r.d.Box.Device(ada.deviceID())
	if err := ada.home().OpenWithRecoveryKey(laptop, words); err == nil {
		t.Fatal("a recovery key opened something before it was typed back")
	}

	other := ada.ok(ada.touch("recovery.choose", map[string]string{"choice": "key"})).str("key")
	if rp := ada.post("/api/recovery/confirm", map[string]string{"key": words}); rp.status != http.StatusBadRequest {
		t.Fatalf("a key that was replaced before it was typed back: %d", rp.status)
	}
	ada.ok(ada.post("/api/recovery/confirm", map[string]string{"key": strings.ToLower(strings.ReplaceAll(other, "-", " "))}))
	if rec := recoveryOf(ada); rec["choice"] != box.RecoveryKey || rec["pending"] != false {
		t.Fatalf("typed back: %v", rec)
	}

	// Choosing something else throws the key away.
	if got := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "recovery.choose", "params": map[string]string{"choice": "none"}})); !strings.Contains(got.str("summary"), "stops working") {
		t.Fatalf("giving up a recovery key does not say so: %q", got.str("summary"))
	}
	ada.ok(ada.touch("recovery.choose", map[string]string{"choice": "none"}))
	ada.home().Lock()
	if err := ada.home().OpenWithRecoveryKey(laptop, other); err == nil {
		t.Fatal("a recovery key outlived the choice to have none")
	}
	ada.ok(ada.unlock())

	// A second passkey is chosen with a link that adds the device.
	chosen := ada.ok(ada.touch("recovery.choose", map[string]string{"choice": "passkey"}))
	phone := r.browser()
	phone.ok(phone.join(tokenOf(t, chosen.str("link")), "", "", "phone"))
	if rec := recoveryOf(ada); rec["choice"] != box.RecoveryPasskey {
		t.Fatalf("a second passkey: %v", rec)
	}

	// Who can open what was said is not for a device that may be lost.
	wren := ada.personaID("Wren")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{wren}}))
	if rp := phone.touch("recovery.choose", map[string]string{"choice": "none"}); rp.status != http.StatusForbidden {
		t.Fatalf("a narrowed device chose: %d %s", rp.status, rp.raw)
	}
	if rp := ada.touch("recovery.choose", map[string]string{"choice": "a guess"}); rp.status != http.StatusBadRequest {
		t.Fatalf("an unknown choice: %d", rp.status)
	}
}

// Somebody who has lost every device is given a new one by the operator,
// and opens what they said with the recovery key they wrote down. The link
// alone opens nothing, for them or for the operator who made it.
func TestGettingBackInWithARecoveryKey(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.grace(ada)
	conv := grace.newConversation(grace.personaID("Finch"))
	r.model.Turns = []llmtest.Turn{{Text: "The heron is by the weir."}}
	grace.say(conv, "where is the heron")
	words := grace.ok(grace.touch("recovery.choose", map[string]string{"choice": "key"})).str("key")
	grace.ok(grace.post("/api/recovery/confirm", map[string]string{"key": words}))
	graceID := grace.me().obj("person")["id"].(string)

	if rp := grace.touch("person.reinvite", map[string]string{"id": graceID}); rp.status != http.StatusForbidden {
		t.Fatalf("somebody who is not the operator made a way back in: %d", rp.status)
	}
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "person.reinvite", "params": map[string]string{"id": graceID}}))
	if s := begin.str("summary"); !strings.Contains(s, "Grace") || !strings.Contains(s, "signs out") {
		t.Fatalf("the approval does not say what the link does: %q", s)
	}
	link := ada.ok(ada.post("/api/touch/finish", ada.assertion(begin))).str("link")

	// Grace is signed in and unlocked when the link is opened, as she
	// would be if the operator had made it to read her.
	fresh := r.browser()
	joined := fresh.ok(fresh.join(tokenOf(t, link), "", "", "new phone"))
	if joined.str("lock") != daemon.LockOther {
		t.Fatalf("arriving by the link: %s", joined.raw)
	}
	if rp := grace.get("/api/me"); rp.status != http.StatusUnauthorized {
		t.Fatalf("her other device is still signed in: %d", rp.status)
	}
	if rp := fresh.get("/api/conversations/" + conv); rp.status != http.StatusLocked {
		t.Fatalf("the link alone read what she said: %d %s", rp.status, rp.raw)
	}
	if st := fresh.ok(fresh.get("/api/state")); st.m["recoveryKey"] != true {
		t.Fatalf("the locked page is not told there is a recovery key: %s", st.raw)
	}
	if rp := fresh.ok(fresh.unlock()); rp.str("lock") != daemon.LockOther {
		t.Fatalf("a touch on the new device alone: %s", rp.raw)
	}

	// The link was the operator's to make, and Grace may have lost
	// nothing. Her own device signing in and unlocking again opens nothing
	// for the one that came by the link: it does not read beside her, and
	// a touch on it is given no copy of the key.
	grace.ok(grace.signin())
	if got := grace.ok(grace.get("/api/conversations/" + conv)); !strings.Contains(string(got.raw), "weir") {
		t.Fatalf("her own device no longer opens what she said: %s", got.raw)
	}
	for _, path := range []string{"/api/conversations/" + conv, "/api/me", "/api/about", "/api/reminders", "/api/events"} {
		if rp := fresh.get(path); rp.status != http.StatusLocked {
			t.Fatalf("%s on the device that came by the link, while she is unlocked: %d %s", path, rp.status, rp.raw)
		}
	}
	if rp := fresh.ok(fresh.unlock()); rp.m["locked"] != true || rp.str("lock") != daemon.LockOther {
		t.Fatalf("a touch on it while she is unlocked: %s", rp.raw)
	}
	if rp := fresh.touch("device.remove", map[string]string{"id": grace.deviceID()}); rp.status != http.StatusLocked {
		t.Fatalf("it approved something: %d %s", rp.status, rp.raw)
	}
	if rp := fresh.ok(fresh.signin()); rp.m["locked"] != true {
		t.Fatalf("signing in on it again: %s", rp.raw)
	}
	if st := fresh.ok(fresh.get("/api/state")); st.m["locked"] != true || st.str("lock") != daemon.LockOther {
		t.Fatalf("its state while she is unlocked: %s", st.raw)
	}
	if d := grace.deviceNamed("new phone"); d["recovering"] != true || d["unlocks"] != "" {
		t.Fatalf("her Devices page does not say what the new device is: %v", d)
	}
	grace.home().Lock()

	withKey := func(key string) reply {
		body := fresh.assertion(fresh.ok(fresh.post("/api/unlock/begin", map[string]string{})))
		body["recoveryKey"] = key
		return fresh.post("/api/unlock/finish", body)
	}
	if rp := withKey("0000-0000-0000-0000-0000-0000-0000-0000"); rp.status != http.StatusForbidden {
		t.Fatalf("another recovery key: %d %s", rp.status, rp.raw)
	}
	if rp := fresh.ok(withKey(words)); rp.m["locked"] != false {
		t.Fatalf("her recovery key: %s", rp.raw)
	}
	if got := fresh.ok(fresh.get("/api/conversations/" + conv)); !strings.Contains(string(got.raw), "weir") {
		t.Fatalf("what she said is not there: %s", got.raw)
	}
	// The new device was given a copy of its own, and needs the recovery
	// key no more.
	fresh.home().Lock()
	if rp := fresh.ok(fresh.unlock()); rp.m["locked"] != false {
		t.Fatalf("the new device alone, afterwards: %s", rp.raw)
	}
	if d := fresh.deviceNamed("new phone"); d["recovering"] != false || d["unlocks"] != box.WrapPasskey {
		t.Fatalf("the new device afterwards: %v", d)
	}
	if strings.Contains(r.logs.String(), words) {
		t.Fatal("the recovery key is in the log")
	}
}

// Somebody who lost every device and chose no way back starts again: what
// was said is gone, and the rest of what is theirs is not.
func TestStartingAgainWithNoWayBack(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.grace(ada)
	grace.ok(grace.touch("recovery.choose", map[string]string{"choice": "none"}))
	grace.ok(grace.touch("about.add", map[string]string{"title": "Name", "body": "Call me Grace."}))
	conv := grace.newConversation(grace.personaID("Finch"))
	r.model.Turns = []llmtest.Turn{{Text: "The heron is by the weir."}}
	grace.say(conv, "where is the heron")
	graceID := grace.me().obj("person")["id"].(string)

	// While her conversations are open there is nothing to start again
	// from.
	if rp := grace.post("/api/unlock/begin", map[string]bool{"startAgain": true}); rp.status != http.StatusConflict {
		t.Fatalf("starting again while unlocked: %d %s", rp.status, rp.raw)
	}

	link := ada.ok(ada.touch("person.reinvite", map[string]string{"id": graceID})).str("link")
	fresh := r.browser()
	fresh.ok(fresh.join(tokenOf(t, link), "", "", "new phone"))
	if st := fresh.ok(fresh.get("/api/state")); st.m["recoveryKey"] != false || st.str("lock") != daemon.LockOther {
		t.Fatalf("state = %s", st.raw)
	}

	begin := fresh.ok(fresh.post("/api/unlock/begin", map[string]bool{"startAgain": true}))
	if s := begin.str("summary"); !strings.Contains(s, "deleted") || !strings.Contains(s, "cannot be undone") {
		t.Fatalf("starting again does not say what it costs: %q", s)
	}
	// What was begun as starting again cannot be begun as one thing and
	// finished as another: the challenge carries it.
	if rp := fresh.ok(fresh.post("/api/unlock/finish", fresh.assertion(begin))); rp.m["locked"] != false {
		t.Fatalf("started again: %s", rp.raw)
	}
	if got := fresh.ok(fresh.get("/api/conversations")); len(got.list("conversations")) != 0 {
		t.Fatalf("conversations survived: %s", got.raw)
	}
	if got := fresh.ok(fresh.get("/api/about")); !strings.Contains(string(got.raw), "Call me Grace.") {
		t.Fatalf("what she wrote about herself did not: %s", got.raw)
	}
	if rec := recoveryOf(fresh); rec["choice"] != "" {
		t.Fatalf("a new key has a way back chosen already: %v", rec)
	}
	// It is a key like any other from here.
	fresh.home().Lock()
	if rp := fresh.ok(fresh.unlock()); rp.m["locked"] != false {
		t.Fatalf("the new key does not unlock: %s", rp.raw)
	}
	// Nobody else was touched.
	if got := ada.ok(ada.get("/api/conversations")); got.status != 200 {
		t.Fatal("somebody else was locked")
	}
}

// The one device that can open a person's conversations is not removed
// while nothing else can.
func TestTheLastDeviceThatOpensTheKeyStays(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	link := ada.ok(ada.touch("device.add", map[string]any{})).str("link")
	phone := r.browser()
	phone.mute = true // it has given the box nothing to wrap a copy under
	phone.ok(phone.join(tokenOf(t, link), "", "", "phone"))
	laptop := ada.deviceID()

	if rp := phone.touch("device.remove", map[string]string{"id": laptop}); rp.status != http.StatusConflict {
		t.Fatalf("the only device that opens the key was removed: %d %s", rp.status, rp.raw)
	}
	phone.mute = false
	phone.ok(phone.touch("device.add", map[string]any{})) // any touch gives it a copy
	phone.ok(phone.touch("device.remove", map[string]string{"id": laptop}))
	phone.home().Lock()
	if rp := phone.ok(phone.unlock()); rp.m["locked"] != false {
		t.Fatalf("the device that was left does not unlock: %s", rp.raw)
	}
}

// Starting again leaves nothing behind that only the old key opened, and no
// container of a conversation that is gone.
func TestStartingAgainTakesSecretsAndContainersWithIt(t *testing.T) {
	r := newRig(t)
	r.scripts()
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Finch")
	r.give(ada, grace)
	finch := grace.personaID("Finch")
	conv := grace.newConversation(finch)
	grace.ok(grace.attach(conv, "notes", []byte("x")))
	grace.ok(grace.addSecret("GH_TOKEN", tokenValue))
	params := scriptTask(finch, "login with $GH_TOKEN\n", "github.com")
	params["secrets"] = []string{"GH_TOKEN"}
	grace.ok(grace.touch("task.create", params))
	if len(r.cells.Containers()) != 1 || len(r.onDisk(tokenValue)) == 0 {
		t.Fatal("there is nothing to leave behind")
	}

	graceID := grace.me().obj("person")["id"].(string)
	link := ada.ok(ada.touch("person.reinvite", map[string]string{"id": graceID})).str("link")
	fresh := r.browser()
	fresh.ok(fresh.join(tokenOf(t, link), "", "", "new phone"))
	begin := fresh.ok(fresh.post("/api/unlock/begin", map[string]bool{"startAgain": true}))
	if s := begin.str("summary"); !strings.Contains(s, "every secret you keep here") {
		t.Errorf("the approval does not say the secrets go: %q", s)
	}
	fresh.ok(fresh.post("/api/unlock/finish", fresh.assertion(begin)))

	if n := len(r.cells.Containers()); n != 0 {
		t.Errorf("%d containers are left", n)
	}
	if got := fresh.secretNames(); got != "" {
		t.Errorf("secrets nothing can open are still listed: %s", got)
	}
	if held := r.onDisk(tokenValue); len(held) != 0 {
		t.Errorf("the task's copy is still readable in %v", held)
	}
	// Its name is free to be used again.
	fresh.ok(fresh.addSecret("GH_TOKEN", "another"))
	if n := len(fresh.ok(fresh.get("/api/tasks")).list("tasks")); n != 1 {
		t.Errorf("%d tasks, and they were to stay", n)
	}
}

// A person who kept a recovery key does not start again. The link that gives
// them a device is the operator's to make, and with it alone nobody deletes
// what they said and takes their place.
func TestStartingAgainIsRefusedToWhoKeptARecoveryKey(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.grace(ada)
	words := grace.ok(grace.touch("recovery.choose", map[string]string{"choice": "key"})).str("key")
	grace.ok(grace.post("/api/recovery/confirm", map[string]string{"key": words}))
	conv := grace.newConversation(grace.personaID("Finch"))
	r.model.Turns = []llmtest.Turn{{Text: "The heron is by the weir."}}
	grace.say(conv, "where is the heron")
	graceID := grace.me().obj("person")["id"].(string)

	link := ada.ok(ada.touch("person.reinvite", map[string]string{"id": graceID})).str("link")
	fresh := r.browser()
	fresh.ok(fresh.join(tokenOf(t, link), "", "", "somebody's phone"))
	rp := fresh.post("/api/unlock/begin", map[string]bool{"startAgain": true})
	if rp.status != http.StatusForbidden || !strings.Contains(string(rp.raw), "recovery key") {
		t.Fatalf("starting again with a recovery key kept: %d %s", rp.status, rp.raw)
	}
	// Asked of the box directly, past the page's first answer, it is the same.
	dev, _, err := r.d.Box.Session(fresh.cookie)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.home().StartAgain(dev, make([]byte, daemon.SecretSize), ""); !errors.Is(err, daemon.ErrHasRecoveryKey) {
		t.Fatalf("the box started again: %v", err)
	}
	if n, err := fresh.home().Store.ConversationStates(); err != nil || len(n) != 1 {
		t.Fatalf("what she said is gone: %v %v", n, err)
	}
}

// A device limited after it began starting again does not finish. It is
// limited because it may be lost, and a lost device deletes nothing.
func TestStartingAgainAsksAgainWhetherTheDeviceIsLimited(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	ada.ok(ada.touch("recovery.choose", map[string]string{"choice": "none"}))
	link := ada.ok(ada.touch("device.add", map[string]any{})).str("link")
	phone := r.browser()
	phone.ok(phone.join(tokenOf(t, link), "", "", "phone"))
	conv := ada.newConversation(ada.personaID("Wren"))
	r.model.Turns = []llmtest.Turn{{Text: "By the weir."}}
	ada.say(conv, "where is the heron")

	ada.home().Lock()
	begin := phone.ok(phone.post("/api/unlock/begin", map[string]bool{"startAgain": true}))
	ada.ok(ada.unlock())
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{ada.personaID("Wren")}}))
	ada.home().Lock()

	if rp := phone.post("/api/unlock/finish", phone.assertion(begin)); rp.status != http.StatusForbidden {
		t.Fatalf("a limited device finished starting again: %d %s", rp.status, rp.raw)
	}
	ada.ok(ada.unlock())
	if got := ada.ok(ada.get("/api/conversations")); len(got.list("conversations")) != 1 {
		t.Fatalf("the conversation is gone: %s", got.raw)
	}
}
