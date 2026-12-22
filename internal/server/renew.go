// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/webauthn"
)

// A device whose passkey signs with P-256 is taken once through making one
// that signs with ML-DSA in its place. Its present passkey approves that
// (passkey.renew), and the approval hands back a registration that offers
// ML-DSA alone: an authenticator that cannot make one makes nothing, and
// the device keeps the passkey it has. Either way the device is marked as
// taken through it, so it is not asked again unless its person asks.

func passkeyRenewSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p struct{}
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if webauthn.PostQuantum(a.device.PublicKey) {
		return shown{}, conflict("this device's passkey is post-quantum already")
	}
	return say("Make a post-quantum passkey for this device, %q, in place of the one you are touching now, which then stops working here.", a.device.Name)
}

func passkeyRenewRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	if webauthn.PostQuantum(a.device.PublicKey) {
		return nil, conflict("this device's passkey is post-quantum already")
	}
	// The person's other passkeys are named so an authenticator that holds
	// one of them refuses; this device's own is not, since the
	// authenticator making the new one is likely the one holding it.
	devices, err := s.d.Box.Devices(a.person.ID)
	if err != nil {
		return nil, err
	}
	exclude := []credentialDescriptor{}
	for _, d := range devices {
		if d.ID != a.device.ID {
			exclude = append(exclude, credentialDescriptor{Type: "public-key", ID: b64(d.CredentialID)})
		}
	}
	p := &pending{kind: pendRenew, device: a.device.ID}
	id, err := s.pending.put(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"renew": map[string]any{
		"id": id,
		// The passkey being replaced, so the page can tell the passkey
		// manager it is no longer known here once the new one is.
		"replaces": b64(a.device.CredentialID),
		"publicKey": map[string]any{
			"challenge": b64(p.challenge),
			"rp":        map[string]string{"id": s.rpID, "name": "fintan"},
			"user": map[string]string{
				"id": b64([]byte(a.person.ID)), "name": a.person.Name, "displayName": a.person.Name,
			},
			"pubKeyCredParams": []map[string]any{{"type": "public-key", "alg": webauthn.Algorithms[0]}},
			"authenticatorSelection": map[string]any{
				"residentKey": "required", "requireResidentKey": true, "userVerification": "required",
			},
			"attestation":        "none",
			"excludeCredentials": exclude,
			"extensions":         prfExtension(),
			"timeout":            int(challengeTTL / time.Millisecond),
		},
	}}, nil
}

// handleRenewFinish puts the passkey just made in place of the device's
// own, and wraps a copy of its person's key under the secret it gave.
func (s *Server) handleRenewFinish(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		ID                string `json:"id"`
		AttestationObject string `json:"attestationObject"`
		ClientDataJSON    string `json:"clientDataJSON"`
		PRF               string `json:"prf"`
		secretJSON
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p, ok := s.pending.take(in.ID, pendRenew)
	if !ok {
		s.fail(w, r, errExpired)
		return
	}
	if p.device != a.device.ID {
		s.fail(w, r, errTouch)
		return
	}
	att, err1 := unb64(in.AttestationObject)
	cdj, err2 := unb64(in.ClientDataJSON)
	if err1 != nil || err2 != nil {
		s.fail(w, r, bad("the passkey's answer could not be read"))
		return
	}
	reg, err := webauthn.VerifyRegistration(att, cdj, s.expected(p.challenge))
	if err != nil {
		s.log.Info("passkey renewal refused", "device", a.device.ID, "err", err)
		s.fail(w, r, bad("the passkey could not be registered"))
		return
	}
	if !webauthn.PostQuantum(reg.COSEKey) {
		s.fail(w, r, bad("that passkey is not post-quantum, so this device keeps the one it has"))
		return
	}
	prf := in.PRF
	if !box.ValidPRF(prf) {
		prf = box.PRFUnknown
	}
	if err := s.d.Box.RenewPasskey(a.device.ID, reg.CredentialID, reg.COSEKey, reg.SignCount, prf); err != nil {
		if errors.Is(err, box.ErrPasskeyTaken) {
			err = conflict(err.Error())
		}
		s.fail(w, r, err)
		return
	}
	s.log.Info("a device's passkey was made post-quantum", "person", a.person.ID, "device", a.device.ID)
	renewed, err := s.d.Box.Device(a.device.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The key is open, or this session could not have approved; the new
	// passkey's secret is given a copy of it, as a new device's is.
	lock, err := s.offer(a.home, renewed, in.secretJSON)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeLock(w, lock)
}

// handleRenewTried records that this device was taken through making a
// post-quantum passkey and none was made. It changes nothing about what the
// device can do, so it takes no touch.
func (s *Server) handleRenewTried(w http.ResponseWriter, r *http.Request, a *authn) {
	if err := s.d.Box.SetPQTried(a.device.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
