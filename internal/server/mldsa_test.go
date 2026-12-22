// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"testing"

	"github.com/TaraTheStar/fintan/internal/webauthntest"
)

// A registration offers ML-DSA-65 before ES256. A passkey made with ML-DSA
// joins, signs in and approves, and the Devices page tells it from one made
// with P-256.
func TestAnMLDSAPasskeyIsOfferedFirstAndShown(t *testing.T) {
	r := newRig(t)
	ada := r.browser()
	ada.key = webauthntest.NewMLDSA()
	begin := ada.ok(ada.post("/api/join/begin", map[string]string{
		"token": r.setupToken(), "personName": "Ada", "personaName": "Wren", "deviceName": "Ada's laptop",
	}))
	params, _ := begin.m["publicKey"].(map[string]any)["pubKeyCredParams"].([]any)
	var algs []float64
	for _, p := range params {
		algs = append(algs, p.(map[string]any)["alg"].(float64))
	}
	if len(algs) != 2 || algs[0] != -49 || algs[1] != -7 {
		t.Fatalf("a registration offers %v, want ML-DSA-65 (-49) then ES256 (-7)", algs)
	}
	att, cd := ada.key.Register(testRPID, testOrigin, challengeOf(t, begin))
	ada.ok(ada.post("/api/join/finish", ada.answer(map[string]string{
		"id": begin.str("id"), "attestationObject": b64(att), "clientDataJSON": b64(cd),
	}, begin)))

	ada.ok(ada.signin())
	phone := r.addDevice(ada, "phone") // approved with the ML-DSA passkey
	if d := ada.deviceNamed("Ada's laptop"); d["postQuantum"] != true {
		t.Fatalf("an ML-DSA passkey is not shown as post-quantum: %v", d)
	}
	if d := ada.deviceNamed("phone"); d["postQuantum"] != false {
		t.Fatalf("a P-256 passkey is shown as post-quantum: %v", d)
	}
	phone.ok(phone.signin())
}

// renew takes a browser through making next in place of its passkey, and
// returns what finishing answered. The browser goes on with next only if it
// was taken.
func (b *browser) renew(next *webauthntest.Key) reply {
	b.r.t.Helper()
	out := b.ok(b.touch("passkey.renew", map[string]any{}))
	opts := reply{status: 200, m: out.m["renew"].(map[string]any)}
	old := b.key
	b.key = next
	att, cd := next.Register(testRPID, testOrigin, challengeOf(b.r.t, opts))
	res := b.post("/api/passkey/renew/finish", b.answer(map[string]string{
		"id": opts.str("id"), "attestationObject": b64(att), "clientDataJSON": b64(cd),
	}, opts))
	if res.status != 200 {
		b.key = old
	}
	return res
}

// A device with a P-256 passkey makes an ML-DSA one in its place, approved
// by the old. It keeps its name and its session, the old passkey stops
// working, and the new one opens its person's key by itself.
func TestAP256PasskeyIsReplacedByAnMLDSAOne(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	if d := ada.deviceNamed("Ada's laptop"); d["postQuantum"] != false || d["pqTried"] != false {
		t.Fatalf("a new P-256 device: %v", d)
	}
	before := ada.me().obj("device")["id"]
	old := ada.key

	// The registration offers ML-DSA alone, and does not name this
	// device's own passkey among those an authenticator must not hold.
	out := ada.ok(ada.touch("passkey.renew", map[string]any{}))
	opts := out.m["renew"].(map[string]any)["publicKey"].(map[string]any)
	if params := opts["pubKeyCredParams"].([]any); len(params) != 1 || params[0].(map[string]any)["alg"] != float64(-49) {
		t.Fatalf("renewing offers %v", params)
	}
	for _, c := range opts["excludeCredentials"].([]any) {
		if c.(map[string]any)["id"] == b64(old.ID) {
			t.Fatal("the passkey being replaced is excluded from making its replacement")
		}
	}

	if rp := ada.renew(webauthntest.NewMLDSA()); rp.status != 200 || rp.m["locked"] != false {
		t.Fatalf("renewing: %d %v", rp.status, rp.m)
	}
	d := ada.deviceNamed("Ada's laptop")
	if d["postQuantum"] != true || d["pqTried"] != true || d["id"] != before {
		t.Fatalf("after renewing: %v", d)
	}

	// The old passkey signs nothing in any more.
	stale := r.browser()
	stale.key = old
	if rp := stale.signin(); rp.status == 200 {
		t.Fatal("the replaced passkey still signs in")
	}
	// The new one opens the key by itself, and approves.
	ada.home().Lock()
	if rp := ada.ok(ada.unlock()); rp.m["locked"] != false {
		t.Fatalf("the new passkey does not open the key: %v", rp.m)
	}
	ada.ok(ada.touch("device.add", map[string]any{}))
	ada.ok(ada.signin())
	// And the other device is untouched.
	if d := ada.deviceNamed("phone"); d["postQuantum"] != false || d["pqTried"] != false {
		t.Fatalf("the other device: %v", d)
	}
	phone.ok(phone.signin())
	// A post-quantum passkey is not offered a replacement.
	if rp := ada.touch("passkey.renew", map[string]any{}); rp.status != http.StatusConflict {
		t.Fatalf("renewing a post-quantum passkey: %d", rp.status)
	}
}

// An authenticator that answers a renewal with a P-256 passkey anyway, or
// none, changes nothing; the page records that the device was tried.
func TestARenewalThatMakesNothingLeavesThePasskey(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	if rp := ada.renew(webauthntest.New()); rp.status != http.StatusBadRequest {
		t.Fatalf("a P-256 passkey made at a renewal: %d %v", rp.status, rp.m)
	}
	if d := ada.deviceNamed("Ada's laptop"); d["postQuantum"] != false {
		t.Fatalf("after a refused renewal: %v", d)
	}
	ada.ok(ada.signin())
	ada.ok(ada.post("/api/passkey/renew/tried", map[string]any{}))
	if d := ada.deviceNamed("Ada's laptop"); d["postQuantum"] != false || d["pqTried"] != true {
		t.Fatalf("after trying: %v", d)
	}
	// Asked again by its person, it is offered again.
	if rp := ada.renew(webauthntest.NewMLDSA()); rp.status != 200 {
		t.Fatalf("renewing after a try: %d %v", rp.status, rp.m)
	}
}

// Only the device that was approved finishes its renewal, and only with the
// challenge that approval gave it.
func TestARenewalIsTheApprovingDevicesAlone(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	out := ada.ok(ada.touch("passkey.renew", map[string]any{}))
	opts := reply{status: 200, m: out.m["renew"].(map[string]any)}
	next := webauthntest.NewMLDSA()
	att, cd := next.Register(testRPID, testOrigin, challengeOf(t, opts))
	body := map[string]string{"id": opts.str("id"), "attestationObject": b64(att), "clientDataJSON": b64(cd)}
	if rp := phone.post("/api/passkey/renew/finish", body); rp.status == 200 {
		t.Fatal("another device finished a renewal it did not approve")
	}
	// The challenge was spent by that try.
	if rp := ada.post("/api/passkey/renew/finish", body); rp.status == 200 {
		t.Fatal("a renewal challenge was used twice")
	}
	// And none is had without a touch.
	att, cd = next.Register(testRPID, testOrigin, randomBytes(32))
	if rp := ada.post("/api/passkey/renew/finish", map[string]string{"id": "made-up", "attestationObject": b64(att), "clientDataJSON": b64(cd)}); rp.status == 200 {
		t.Fatal("a renewal finished with no approval")
	}
	if d := ada.deviceNamed("Ada's laptop"); d["postQuantum"] != false {
		t.Fatalf("after the refusals: %v", d)
	}
}
