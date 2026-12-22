// SPDX-License-Identifier: AGPL-3.0-or-later

// Package webauthn is the pure verification core behind signing in with a
// passkey. It has no daemon dependencies: it parses the two binary structures
// a browser authenticator produces — the fixed-layout authenticatorData and
// the CBOR-encoded COSE public key — and verifies a get() assertion or a
// create() registration against the values the relying party issued
// (challenge, origin, RP id).
//
// The surface is deliberately two key types. ML-DSA-65 is offered first, and
// a passkey is ES256 on P-256 when its authenticator cannot make one, which
// most cannot (the iOS Secure Enclave supports no other curve). Both are
// verified with the standard library: crypto/mldsa and crypto/ecdsa.
// Registrations are enrolled with
// "none" attestation — we trust the enrolment channel (a link made on the box
// or by somebody signed in), not a hardware manufacturer's attestation
// statement — so the attestation statement is not parsed at all. That is the
// whole reason this is a small hand-rolled core and not
// github.com/go-webauthn/webauthn, whose extra modules exist to verify
// attestation formats we do not use.
//
// Only stdlib crypto plus github.com/fxamacker/cbor/v2 (the same CBOR library
// go-webauthn itself trusts) is used.
package webauthn

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// UP is the User Present flag (authenticatorData flags bit 0): the
// authenticator confirmed a user gesture. WebAuthn requires it set on every
// assertion and registration, so it is the one flag this core enforces.
const flagUserPresent = 0x01

// flagUserVerified says the authenticator checked who was touching it: a
// fingerprint, a face, a PIN.
const flagUserVerified = 0x04

// Expected carries the relying-party values an assertion or registration is
// checked against. Challenge is the raw nonce bytes the daemon issued (not the
// base64url text the client echoes); Origins is the exact set of acceptable
// clientData.origin strings; RPID is the relying-party id whose SHA-256 must
// equal the authenticatorData rpIdHash.
type Expected struct {
	Challenge []byte
	Origins   []string
	RPID      string
	// RequireUserVerification refuses a response whose authenticator did not
	// verify the user. Presence alone means somebody touched it; without
	// verification, anybody who picks up a person's security key is that
	// person.
	RequireUserVerification bool
}

// clientData is the subset of the collected client data JSON this core checks.
// The remaining fields (crossOrigin, tokenBinding) are not
// load-bearing for a LAN deployment and are ignored.
type clientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

// checkClientData verifies the collected client data against exp for a given
// ceremony type ("webauthn.get" or "webauthn.create"). The challenge is
// compared in constant time to blunt any timing signal, and the origin must
// match one of the allowed values exactly — this is a second, independent line
// behind the transport-level Origin check the WS upgrade already passed.
func checkClientData(clientDataJSON []byte, wantType string, exp Expected) error {
	var cd clientData
	if err := json.Unmarshal(clientDataJSON, &cd); err != nil {
		return fmt.Errorf("webauthn: bad clientDataJSON: %w", err)
	}
	if cd.Type != wantType {
		return fmt.Errorf("webauthn: clientData type = %q, want %q", cd.Type, wantType)
	}
	got, err := base64.RawURLEncoding.DecodeString(cd.Challenge)
	if err != nil {
		return fmt.Errorf("webauthn: clientData challenge is not base64url: %w", err)
	}
	if subtle.ConstantTimeCompare(got, exp.Challenge) != 1 {
		return fmt.Errorf("webauthn: challenge mismatch")
	}
	if !originAllowed(cd.Origin, exp.Origins) {
		return fmt.Errorf("webauthn: origin %q is not allowed", cd.Origin)
	}
	return nil
}

// originAllowed reports whether origin exactly matches one of the allowed
// origins. An empty allow-list allows nothing — the caller must supply the
// effective origin, so a missing list is a misconfiguration, never "any".
func originAllowed(origin string, allowed []string) bool {
	for _, a := range allowed {
		if origin == a {
			return true
		}
	}
	return false
}

// checkRPIDHash verifies that rpIDHash is the SHA-256 of the expected RP id.
func checkRPIDHash(rpIDHash []byte, rpID string) error {
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(rpIDHash, want[:]) != 1 {
		return fmt.Errorf("webauthn: rpIdHash does not match RP id %q", rpID)
	}
	return nil
}

// checkSignCount enforces the clone-detection rule. Many authenticators keep no counter and always
// report 0; that is allowed only while it stays 0 on both sides. But once
// either the stored or the presented count is non-zero, the counter is live and
// must strictly advance — a presented count that did not exceed the stored one
// means two authenticators share the credential (one is a clone), and the
// assertion is refused.
func checkSignCount(stored, presented uint32) error {
	if stored == 0 && presented == 0 {
		return nil
	}
	if presented <= stored {
		return fmt.Errorf("webauthn: sign count did not advance (stored %d, presented %d) — possible cloned credential", stored, presented)
	}
	return nil
}
