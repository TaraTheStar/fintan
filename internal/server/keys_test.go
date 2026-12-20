// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/webauthntest"
)

// home is the live state of the person a browser is signed in as.
func (b *browser) home() *daemon.Home {
	b.r.t.Helper()
	d, _, err := b.r.d.Box.Session(b.cookie)
	if err != nil {
		b.r.t.Fatal(err)
	}
	h, err := b.r.d.Home(d.Person)
	if err != nil {
		b.r.t.Fatal(err)
	}
	return h
}

// lockOf is what the box says a signed-in browser's lock is.
func (b *browser) lockOf() string {
	b.r.t.Helper()
	st := b.ok(b.get("/api/state"))
	if st.m["signedIn"] != true {
		b.r.t.Fatalf("not signed in: %s", st.raw)
	}
	if locked := st.m["locked"] == true; locked != (st.str("lock") != "") {
		b.r.t.Fatalf("locked and its reason disagree: %s", st.raw)
	}
	return st.str("lock")
}

// everything is one request to each thing a signed-in page can ask for.
var everything = []struct{ method, path string }{
	{"GET", "/api/me"},
	{"GET", "/api/events"},
	{"GET", "/api/about"},
	{"GET", "/api/conversations"},
	{"POST", "/api/conversations"},
	{"GET", "/api/reminders"},
	{"GET", "/api/notices"},
	{"GET", "/api/push"},
	{"GET", "/api/search?q=kiln"},
	{"GET", "/api/tasks"},
	{"GET", "/api/devices"},
	{"GET", "/api/people"},
	{"POST", "/api/touch/begin"},
}

// A session is not enough to read. With the key dropped, a device that is
// still signed in is told it is locked by everything, and one touch opens
// it again.
func TestASessionWithoutTheKeyReadsNothing(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	conv := ada.newConversation(wren)
	r.model.Turns = []llmtest.Turn{{Text: "The kiln is on Marsh Lane."}}
	ada.say(conv, "where is the kiln")
	if lock := ada.lockOf(); lock != daemon.LockNone {
		t.Fatalf("joining left the device locked: %q", lock)
	}

	ada.home().Lock()
	if lock := ada.lockOf(); lock != daemon.LockTouch {
		t.Fatalf("lock = %q, want %q", lock, daemon.LockTouch)
	}
	paths := append([]struct{ method, path string }{
		{"GET", "/api/conversations/" + conv},
		{"POST", "/api/conversations/" + conv + "/messages"},
		{"GET", "/api/personas/" + wren + "/memory"},
	}, everything...)
	for _, p := range paths {
		var body any
		if p.method == "POST" {
			body = map[string]any{}
		}
		rp := ada.do(p.method, p.path, body)
		if rp.status != http.StatusLocked {
			t.Errorf("%s %s while locked: %d %s", p.method, p.path, rp.status, rp.raw)
		}
		if strings.Contains(string(rp.raw), "kiln") || strings.Contains(string(rp.raw), "Wren") {
			t.Errorf("%s %s while locked said something: %s", p.method, p.path, rp.raw)
		}
	}

	// Whoever holds the cookie and not the passkey gets no further.
	thief := r.browser()
	thief.cookie = ada.cookie
	begin := thief.ok(thief.post("/api/unlock/begin", map[string]string{}))
	if rp := thief.post("/api/unlock/finish", thief.assertion(begin)); rp.status != http.StatusForbidden {
		t.Fatalf("another passkey unlocked: %d %s", rp.status, rp.raw)
	}
	forged := thief.assertion(thief.ok(thief.post("/api/unlock/begin", map[string]string{})))
	forged["credentialId"] = b64(ada.key.ID)
	if rp := thief.post("/api/unlock/finish", forged); rp.status != http.StatusForbidden {
		t.Fatalf("a forged assertion unlocked: %d %s", rp.status, rp.raw)
	}
	if ada.home().Unlocked() {
		t.Fatal("the key came back without its passkey")
	}

	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the passkey did not unlock: %s", rp.raw)
	}
	if got := ada.ok(ada.get("/api/conversations/" + conv)); !strings.Contains(string(got.raw), "Marsh Lane") {
		t.Fatalf("unlocked, and the conversation is not there: %s", got.raw)
	}
}

// An unlock is its own ceremony: it approves nothing, an approval's
// challenge does not unlock, and only the device that began it finishes it.
func TestAnUnlockIsBoundToItsDeviceAndItsCeremony(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")

	begin := ada.ok(ada.post("/api/unlock/begin", map[string]string{}))
	if rp := phone.post("/api/unlock/finish", phone.assertion(begin)); rp.status/100 == 2 {
		t.Fatalf("another device finished an unlock: %s", rp.raw)
	}
	begin = ada.ok(ada.post("/api/unlock/begin", map[string]string{}))
	if rp := ada.post("/api/touch/finish", ada.assertion(begin)); rp.status/100 == 2 {
		t.Fatalf("an unlock was taken for an approval: %s", rp.raw)
	}
	touch := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "device.add", "params": map[string]any{}}))
	if rp := ada.post("/api/unlock/finish", ada.assertion(touch)); rp.status/100 == 2 {
		t.Fatalf("an approval was taken for an unlock: %s", rp.raw)
	}
	signin := ada.ok(ada.post("/api/signin/begin", map[string]string{}))
	if rp := ada.post("/api/unlock/finish", ada.assertion(signin)); rp.status/100 == 2 {
		t.Fatalf("a sign-in was taken for an unlock: %s", rp.raw)
	}
	anon := r.browser()
	if rp := anon.post("/api/unlock/begin", map[string]string{}); rp.status != http.StatusUnauthorized {
		t.Fatalf("unlock with no session: %d", rp.status)
	}
}

// Signing in unlocks with the one touch, and the key goes when its person
// signs out of their last session, not before.
func TestTheKeyLastsAsLongAsSomebodyIsSignedIn(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	home := ada.home()

	ada.ok(ada.post("/api/signout", map[string]string{}))
	if !home.Unlocked() {
		t.Fatal("the key was dropped while another device was signed in")
	}
	phone.ok(phone.get("/api/conversations"))
	phone.ok(phone.post("/api/signout", map[string]string{}))
	if home.Unlocked() {
		t.Fatal("the key outlived its person's last session")
	}

	if rp := ada.ok(ada.signin()); rp.m["locked"] != false {
		t.Fatalf("signing in did not unlock: %s", rp.raw)
	}
	ada.ok(ada.get("/api/conversations"))
	// The phone was given a copy of its own as it joined.
	ada.ok(ada.post("/api/signout", map[string]string{}))
	if rp := phone.ok(phone.signin()); rp.m["locked"] != false {
		t.Fatalf("a second device did not unlock by itself: %s", rp.raw)
	}

	// Removing a device ends its sessions, and counts the same.
	ada.ok(ada.signin())
	other := r.grace(ada)
	ada.ok(ada.touch("device.remove", map[string]string{"id": phone.deviceIDFrom(ada, "phone")}))
	if !home.Unlocked() || !other.home().Unlocked() {
		t.Fatal("removing one device locked somebody")
	}
}

// grace is a second person on the box.
func (r *rig) grace(operator *browser) *browser { return r.invite(operator, "Grace", "Finch") }

// deviceIDFrom finds a device's id by name, as another of its person's
// devices lists it.
func (b *browser) deviceIDFrom(lister *browser, name string) string {
	return lister.deviceNamed(name)["id"].(string)
}

// A device that joins while its person's key is not open cannot be given a
// copy, and says so. Once another device has unlocked, one touch on it is
// enough, then and afterwards.
func TestADeviceAddedWhileLockedWaitsForAnother(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	link := ada.ok(ada.touch("device.add", map[string]any{})).str("link")
	ada.home().Lock() // as a restart of the box would

	phone := r.browser()
	joined := phone.ok(phone.join(tokenOf(t, link), "", "", "phone"))
	if joined.m["locked"] != true || joined.str("lock") != daemon.LockOther {
		t.Fatalf("joined with nobody unlocked: %s", joined.raw)
	}
	if rp := phone.get("/api/conversations"); rp.status != http.StatusLocked {
		t.Fatalf("a device with no copy of the key read something: %d", rp.status)
	}
	if rp := phone.ok(phone.unlock()); rp.str("lock") != daemon.LockOther {
		t.Fatalf("a device with no copy of the key unlocked: %s", rp.raw)
	}

	ada.ok(ada.unlock())
	// The key is open now, so the phone reads; its next touch gives it a
	// copy of its own.
	phone.ok(phone.get("/api/conversations"))
	if phone.lockOf() != daemon.LockNone {
		t.Fatal("one device unlocking was not enough for the other")
	}
	phone.ok(phone.unlock())
	ada.home().Lock()
	if rp := phone.ok(phone.unlock()); rp.m["locked"] != false {
		t.Fatalf("the phone did not unlock by itself afterwards: %s", rp.raw)
	}
}

// One security key is carried between two browsers, and to the box is one
// device. The laptop's browser passes the passkey's secret on; the phone's
// does not and keeps a key of its own. Signing in on the phone does not
// take away what the laptop opens with, and clearing the phone's data
// costs only the phone.
func TestOneSecurityKeyInTwoBrowsers(t *testing.T) {
	r := newRig(t)
	laptop := r.first("Ada", "Wren")
	conv := laptop.newConversation(laptop.personaID("Wren"))
	laptop.say(conv, "the heron stood in the reeds")

	phone := r.browser()
	phone.key, phone.deaf = laptop.key, true
	if rp := phone.ok(phone.signin()); rp.m["locked"] != false {
		t.Fatalf("the phone, with its person unlocked on the laptop: %s", rp.raw)
	}
	if phone.deviceID() != laptop.deviceID() {
		t.Fatal("one passkey became two devices")
	}
	d := laptop.deviceNamed("Ada's laptop")
	if d["unlocks"] != box.WrapPasskey || d["browsers"] != float64(1) || d["prf"] != box.PRFYes {
		t.Fatalf("the device after a second browser used it: %v", d)
	}

	laptop.home().Lock() // as a restart of the box would
	if rp := laptop.ok(laptop.unlock()); rp.m["locked"] != false {
		t.Fatalf("the laptop after the phone signed in: %s", rp.raw)
	}
	laptop.home().Lock()
	if rp := phone.ok(phone.unlock()); rp.m["locked"] != false {
		t.Fatalf("the phone by itself: %s", rp.raw)
	}
	if rp := phone.ok(phone.get("/api/conversations/" + conv)); !strings.Contains(string(rp.raw), "the heron stood in the reeds") {
		t.Fatalf("the phone did not read what was said on the laptop: %s", rp.raw)
	}

	// The phone's browser clears its data when it closes. It then waits
	// for the laptop, and the laptop is not waiting for anything.
	laptop.home().Lock()
	phone.loseDeviceKey()
	if rp := phone.ok(phone.signin()); rp.str("lock") != daemon.LockOther {
		t.Fatalf("the phone with a new key and nobody unlocked: %s", rp.raw)
	}
	if rp := laptop.ok(laptop.unlock()); rp.m["locked"] != false {
		t.Fatalf("the laptop after the phone lost its key: %s", rp.raw)
	}
	if rp := phone.ok(phone.unlock()); rp.m["locked"] != false {
		t.Fatalf("the phone, once the laptop had unlocked: %s", rp.raw)
	}
	laptop.home().Lock()
	if rp := phone.ok(phone.unlock()); rp.m["locked"] != false {
		t.Fatalf("the phone by itself with its new key: %s", rp.raw)
	}
}

// Some passkeys give a secret only once they have been made. A person who
// joins with one is signed in and locked, and their first touch makes the
// key.
func TestAPasskeyThatGivesItsSecretLate(t *testing.T) {
	r := newRig(t)
	ada := r.browser()
	ada.mute = true
	joined := ada.ok(ada.join(r.setupToken(), "Ada", "Wren", "laptop"))
	if joined.str("lock") != daemon.LockNew {
		t.Fatalf("joined with no secret: %s", joined.raw)
	}
	if rp := ada.get("/api/me"); rp.status != http.StatusLocked {
		t.Fatalf("a person with no key read something: %d", rp.status)
	}
	if rp := ada.ok(ada.unlock()); rp.str("lock") != daemon.LockNew {
		t.Fatalf("a touch with no secret made a key: %s", rp.raw)
	}
	ada.mute = false
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the first secret did not make the key: %s", rp.raw)
	}
	ada.me()
}

// A secret of the wrong shape is no secret, whatever it claims to be.
func TestAMalformedSecretOpensNothing(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	ada.home().Lock()
	for name, change := range map[string]func(m map[string]string){
		"short":          func(m map[string]string) { m["secret"] = b64([]byte("short")) },
		"not base64":     func(m map[string]string) { m["secret"] = "!!!" },
		"unknown source": func(m map[string]string) { m["secretFrom"] = "elsewhere" },
		"another key's":  func(m map[string]string) { m["secret"] = b64(webauthntest.New().Secret([]byte("x"))) },
	} {
		body := ada.assertion(ada.ok(ada.post("/api/unlock/begin", map[string]string{})))
		change(body)
		if rp := ada.ok(ada.post("/api/unlock/finish", body)); rp.m["locked"] != true {
			t.Errorf("%s: unlocked: %s", name, rp.raw)
		}
	}
}

// The secret a device gives is used and thrown away. It is in no log line.
func TestASecretIsNeverLogged(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	ada.home().Lock()
	// A failure and a success of each ceremony that carries one.
	bad := ada.assertion(ada.ok(ada.post("/api/unlock/begin", map[string]string{})))
	bad["signature"] = b64([]byte("not a signature"))
	ada.post("/api/unlock/finish", bad)
	ada.ok(ada.unlock())
	ada.ok(ada.signin())
	ada.ok(ada.touch("device.add", map[string]any{}))
	phone.ok(phone.unlock())

	logged := r.logs.String()
	if !strings.Contains(logged, "unlock refused") {
		t.Fatalf("the log this test reads is not the box's: %q", logged)
	}
	for _, b := range []*browser{ada, phone} {
		secret := b.key.Secret(prfSalt)
		for _, form := range []string{b64(secret), string(secret)} {
			if strings.Contains(logged, form) {
				t.Fatal("a device's secret is in the log")
			}
		}
	}
}

// A page left open opens its stream again whenever the connection drops.
// That is the page and not its person, and does not keep their key.
func TestAnOpenPageDoesNotKeepTheKey(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	ada.ok(ada.get("/api/conversations"))
	// The reader has gone by the time it is answered.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	stream := func() reply {
		return ada.send(ada.request(http.MethodGet, "/api/events", nil).WithContext(gone))
	}
	for range 3 {
		r.clock.pass(daemon.KeyIdle / 4)
		if rp := stream(); rp.status != http.StatusOK {
			t.Fatalf("the stream did not open: %d %s", rp.status, rp.raw)
		}
	}
	r.clock.pass(daemon.KeyIdle / 4)
	if rp := stream(); rp.status != http.StatusLocked || ada.home().Unlocked() {
		t.Fatalf("a page left open kept the key: %d", rp.status)
	}
	// Her asking for something does keep it.
	ada.ok(ada.unlock())
	for range 3 {
		r.clock.pass(daemon.KeyIdle / 2)
		ada.ok(ada.get("/api/conversations"))
	}
}
