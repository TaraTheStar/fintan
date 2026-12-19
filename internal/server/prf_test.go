// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"testing"

	"github.com/TaraTheStar/fintan/internal/box"
)

// deviceNamed is one of the person's devices as the Devices page lists it.
func (b *browser) deviceNamed(name string) map[string]any {
	b.r.t.Helper()
	for _, d := range b.ok(b.get("/api/devices")).list("devices") {
		if d["name"] == name {
			return d
		}
	}
	b.r.t.Fatalf("no device named %q", name)
	return nil
}

// Every ceremony asks the passkey for a secret, and the box keeps what each
// passkey answered so the Devices page can say.
func TestTheBoxRecordsWhatEachPasskeyAnswers(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	if d := ada.deviceNamed("Ada's laptop"); d["prf"] != box.PRFYes || d["prfAsked"] != true {
		t.Fatalf("a passkey that gives a secret: %v", d)
	}

	// A security key that gives none says so as it joins.
	link := ada.ok(ada.touch("device.add", map[string]any{})).str("link")
	key := r.browser()
	key.key.NoPRF = true
	key.ok(key.join(tokenOf(t, link), "", "", "security key"))
	if d := ada.deviceNamed("security key"); d["prf"] != box.PRFNo || d["prfAsked"] != true {
		t.Fatalf("a passkey that gives no secret: %v", d)
	}

	// A device from before the box asked says nothing until it is used.
	old, err := r.d.Box.DeviceByCredential(ada.key.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Box.SetDevicePRF(old.ID, box.PRFUnknown); err != nil {
		t.Fatal(err)
	}
	if d := ada.deviceNamed("Ada's laptop"); d["prf"] != box.PRFUnknown {
		t.Fatalf("not asked yet: %v", d)
	}
	ada.ok(ada.signin())
	if d := ada.deviceNamed("Ada's laptop"); d["prf"] != box.PRFYes {
		t.Fatalf("signing in did not record the answer: %v", d)
	}
	if err := r.d.Box.SetDevicePRF(old.ID, box.PRFUnknown); err != nil {
		t.Fatal(err)
	}
	ada.ok(ada.touch("device.add", map[string]any{}))
	if d := ada.deviceNamed("Ada's laptop"); d["prf"] != box.PRFYes {
		t.Fatalf("an approval did not record the answer: %v", d)
	}

	// The same passkey used from a browser that gets no secret from it
	// does not mark it down.
	begin := ada.ok(ada.post("/api/signin/begin", map[string]string{}))
	body := ada.assertion(begin)
	body["prf"] = box.PRFIgnored
	delete(body, "secret")
	delete(body, "secretFrom")
	ada.ok(ada.post("/api/signin/finish", body))
	if d := ada.deviceNamed("Ada's laptop"); d["prf"] != box.PRFYes {
		t.Fatalf("a browser that got no secret marked the passkey down: %v", d)
	}

	// The report is one of a fixed few words. Anything else is dropped.
	begin = key.ok(key.post("/api/signin/begin", map[string]string{}))
	body = key.assertion(begin)
	body["prf"] = "<b>yes</b>"
	key.ok(key.post("/api/signin/finish", body))
	if d := ada.deviceNamed("security key"); d["prf"] != box.PRFNo {
		t.Fatalf("a made-up report was kept: %v", d)
	}
}
