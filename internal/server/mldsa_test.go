// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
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
