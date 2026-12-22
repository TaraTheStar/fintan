// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// The test is the authenticator: it mints a P-256 key, hand-builds the exact
// binary structures a browser would (authenticatorData, clientDataJSON, the
// COSE key, an attestationObject), and signs them — so the verifier is
// exercised against real, self-consistent inputs with no browser in the loop.

const (
	testRPID   = "fintan.lan"
	testOrigin = "https://fintan.lan"
)

// xy returns the 32-byte affine coordinates of a P-256 public key via
// crypto/ecdh (the uncompressed encoding is 0x04‖X‖Y), avoiding the deprecated
// ecdsa.PublicKey.X/Y fields.
func xy(t *testing.T, pub *ecdsa.PublicKey) (x, y []byte) {
	t.Helper()
	ek, err := pub.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	b := ek.Bytes() // 0x04 ‖ X(32) ‖ Y(32)
	return b[1:33], b[33:65]
}

// encodeCOSE encodes an ECDSA P-256 public key as a COSE_Key (the form an
// authenticator emits and the registry stores).
func encodeCOSE(t *testing.T, pub *ecdsa.PublicKey) []byte {
	t.Helper()
	x, y := xy(t, pub)
	b, err := cbor.Marshal(map[int]any{1: coseKeyTypeEC2, 3: coseAlgES256, -1: coseCurveP256, -2: x, -3: y})
	if err != nil {
		t.Fatalf("marshal COSE: %v", err)
	}
	return b
}

// buildAuthData assembles an authenticatorData. When coseKey is non-nil the AT
// flag is set and attested credential data (a zero AAGUID, credential id, and
// the key) is appended — the registration shape; otherwise it is the bare
// assertion shape.
func buildAuthData(rpID string, flags byte, signCount uint32, credID, coseKey []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	ad := make([]byte, 0, 37)
	ad = append(ad, h[:]...)
	ad = append(ad, flags)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	ad = append(ad, sc[:]...)
	if coseKey != nil {
		ad = append(ad, make([]byte, 16)...) // AAGUID
		var idLen [2]byte
		binary.BigEndian.PutUint16(idLen[:], uint16(len(credID)))
		ad = append(ad, idLen[:]...)
		ad = append(ad, credID...)
		ad = append(ad, coseKey...)
	}
	return ad
}

// clientDataJSON builds the collected client data for a ceremony type.
func clientDataJSON(t *testing.T, typ string, challenge []byte, origin string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]string{
		"type":      typ,
		"challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin":    origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sign produces the ES256 signature over authData ‖ SHA-256(clientDataJSON).
func sign(t *testing.T, priv *ecdsa.PrivateKey, authData, clientData []byte) []byte {
	t.Helper()
	ch := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), ch[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func expected(challenge []byte) Expected {
	return Expected{Challenge: challenge, Origins: []string{testOrigin}, RPID: testRPID}
}

// A well-formed assertion from the enrolled key verifies and returns the
// presented sign count.
func TestVerifyAssertionOK(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	challenge := []byte("a-random-nonce-0123456789")

	authData := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
	cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
	a := Assertion{AuthenticatorData: authData, ClientDataJSON: cd, Signature: sign(t, key, authData, cd)}

	got, err := VerifyAssertion(a, cose, 3, expected(challenge))
	if err != nil {
		t.Fatalf("VerifyAssertion: %v", err)
	}
	if got != 7 {
		t.Fatalf("new sign count = %d, want 7", got)
	}
}

// Each negative control breaks exactly one thing about an otherwise-valid
// assertion and asserts the verifier refuses it. Building the good assertion in
// each subtest keeps the mutations independent.
func TestVerifyAssertionNegativeControls(t *testing.T) {
	challenge := []byte("a-random-nonce-0123456789")
	cases := []struct {
		name  string
		build func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) // returns assertion, cose, stored, exp
	}{
		{"flipped signature bit", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
			sig := sign(t, key, ad, cd)
			sig[len(sig)-1] ^= 0x01
			return Assertion{ad, cd, sig}, cose, 3, expected(challenge)
		}},
		{"wrong challenge", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.get", []byte("a-DIFFERENT-nonce-9876"), testOrigin)
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 3, expected(challenge)
		}},
		{"wrong origin", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.get", challenge, "https://evil.example")
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 3, expected(challenge)
		}},
		{"user-present flag clear", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, 0x00, 7, nil, nil) // no UP
			cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 3, expected(challenge)
		}},
		{"wrong rp id", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData("other.lan", flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 3, expected(challenge)
		}},
		{"sign count clone (not advanced)", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, flagUserPresent, 5, nil, nil) // presented 5
			cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 5, expected(challenge) // stored 5, 5 !> 5
		}},
		{"wrong type (create not get)", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey)
			ad := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.create", challenge, testOrigin)
			return Assertion{ad, cd, sign(t, key, ad, cd)}, cose, 3, expected(challenge)
		}},
		{"different key signs", func(t *testing.T, key *ecdsa.PrivateKey) (Assertion, []byte, uint32, Expected) {
			cose := encodeCOSE(t, &key.PublicKey) // registry holds key's public part
			other := newKey(t)                    // but a different key signs
			ad := buildAuthData(testRPID, flagUserPresent, 7, nil, nil)
			cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
			return Assertion{ad, cd, sign(t, other, ad, cd)}, cose, 3, expected(challenge)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := newKey(t)
			a, cose, stored, exp := tc.build(t, key)
			if _, err := VerifyAssertion(a, cose, stored, exp); err == nil {
				t.Fatalf("%s: verification succeeded, want refusal", tc.name)
			}
		})
	}
}

// A sign count of zero on both sides is legal (an authenticator that keeps no
// counter) — the clone rule only bites once a counter goes live.
func TestVerifyAssertionZeroSignCountAllowed(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	challenge := []byte("nonce-zero-counter-000000")
	ad := buildAuthData(testRPID, flagUserPresent, 0, nil, nil)
	cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
	a := Assertion{ad, cd, sign(t, key, ad, cd)}
	if _, err := VerifyAssertion(a, cose, 0, expected(challenge)); err != nil {
		t.Fatalf("zero/zero sign count should verify: %v", err)
	}
}

// A "none"-attestation registration parses out the credential id and key, and
// the key it yields verifies a subsequent assertion — the round trip the daemon
// relies on.
func TestVerifyRegistrationOK(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	credID := []byte("credential-id-bytes")
	challenge := []byte("registration-nonce-abcdef")

	authData := buildAuthData(testRPID, flagUserPresent|flagAttestedCredentialData, 0, credID, cose)
	att, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		t.Fatal(err)
	}
	cd := clientDataJSON(t, "webauthn.create", challenge, testOrigin)

	reg, err := VerifyRegistration(att, cd, expected(challenge))
	if err != nil {
		t.Fatalf("VerifyRegistration: %v", err)
	}
	if string(reg.CredentialID) != string(credID) {
		t.Fatalf("credential id = %q, want %q", reg.CredentialID, credID)
	}
	if string(reg.COSEKey) != string(cose) {
		t.Fatalf("stored COSE key does not round-trip")
	}

	// The extracted key must verify an assertion signed by the enrolled key.
	ac := []byte("later-assertion-nonce-123")
	ad2 := buildAuthData(testRPID, flagUserPresent, 1, nil, nil)
	cd2 := clientDataJSON(t, "webauthn.get", ac, testOrigin)
	a := Assertion{ad2, cd2, sign(t, key, ad2, cd2)}
	if _, err := VerifyAssertion(a, reg.COSEKey, reg.SignCount, expected(ac)); err != nil {
		t.Fatalf("assertion against registered key failed: %v", err)
	}
}

// A registration whose attestation format is anything but "none" is refused —
// we trust the enrolment channel, not a manufacturer attestation we do not
// parse.
func TestVerifyRegistrationRejectsAttestation(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	credID := []byte("credential-id-bytes")
	challenge := []byte("registration-nonce-abcdef")
	authData := buildAuthData(testRPID, flagUserPresent|flagAttestedCredentialData, 0, credID, cose)
	att, err := cbor.Marshal(map[string]any{
		"fmt":      "packed", // not "none"
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		t.Fatal(err)
	}
	cd := clientDataJSON(t, "webauthn.create", challenge, testOrigin)
	if _, err := VerifyRegistration(att, cd, expected(challenge)); err == nil {
		t.Fatal("a non-none attestation should be refused")
	}
}

// parseCOSEKey decodes the fixed COSE labels into the exact coordinates encoded
// — a deterministic check on the CBOR label mapping, independent of any signing.
func TestParseCOSEKeyCoordinates(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	pub, err := parseCOSEKey(cose)
	if err != nil {
		t.Fatalf("parseCOSEKey: %v", err)
	}
	px, py := xy(t, pub.es256)
	kx, ky := xy(t, &key.PublicKey)
	if string(px) != string(kx) || string(py) != string(ky) {
		t.Fatal("parsed coordinates do not match the encoded key")
	}
}

// A COSE key advertising an algorithm other than the one its type is
// accepted with is refused, even though the key itself is valid.
func TestParseCOSEKeyRejectsWrongAlg(t *testing.T) {
	key := newKey(t)
	x, y := xy(t, &key.PublicKey)
	pq, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]map[int]any{
		"EC2 with EdDSA":     {1: coseKeyTypeEC2, 3: -8, -1: coseCurveP256, -2: x, -3: y},
		"EC2 with ML-DSA":    {1: coseKeyTypeEC2, 3: coseAlgMLDSA65, -1: coseCurveP256, -2: x, -3: y},
		"AKP with ES256":     {1: coseKeyTypeAKP, 3: coseAlgES256, -1: pq.PublicKey().Bytes()},
		"AKP with ML-DSA-44": {1: coseKeyTypeAKP, 3: -48, -1: pq.PublicKey().Bytes()},
		"AKP with no alg":    {1: coseKeyTypeAKP, -1: pq.PublicKey().Bytes()},
		"AKP cut short":      {1: coseKeyTypeAKP, 3: coseAlgMLDSA65, -1: pq.PublicKey().Bytes()[:1951]},
		"OKP":                {1: 1, 3: -8, -1: 6, -2: x},
	} {
		b, err := cbor.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseCOSEKey(b); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// With user verification required, a response that shows only presence is
// refused, for an assertion and for a registration alike.
func TestUserVerificationCanBeRequired(t *testing.T) {
	key := newKey(t)
	cose := encodeCOSE(t, &key.PublicKey)
	challenge := []byte("a-random-nonce-0123456789")
	exp := expected(challenge)
	exp.RequireUserVerification = true

	for flags, want := range map[byte]bool{flagUserPresent: false, flagUserPresent | flagUserVerified: true} {
		ad := buildAuthData(testRPID, flags, 7, nil, nil)
		cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
		_, err := VerifyAssertion(Assertion{AuthenticatorData: ad, ClientDataJSON: cd, Signature: sign(t, key, ad, cd)}, cose, 3, exp)
		if (err == nil) != want {
			t.Errorf("assertion with flags %#x: err = %v", flags, err)
		}

		rad := buildAuthData(testRPID, flags|flagAttestedCredentialData, 0, []byte("cred"), cose)
		att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": rad})
		_, err = VerifyRegistration(att, clientDataJSON(t, "webauthn.create", challenge, testOrigin), exp)
		if (err == nil) != want {
			t.Errorf("registration with flags %#x: err = %v", flags, err)
		}
	}
}

// What a registration asks the box to keep is bounded: a credential id no
// longer than the specification allows, and a key no larger than the largest
// kind accepted could be.
func TestRegistrationSizesAreBounded(t *testing.T) {
	key := encodeCOSE(t, &newKey(t).PublicKey)
	flags := byte(0x01 | 0x04 | flagAttestedCredentialData)
	if _, err := parseAuthenticatorData(buildAuthData(testRPID, flags, 0, bytes.Repeat([]byte{1}, maxCredentialID), key)); err != nil {
		t.Errorf("the longest id allowed was refused: %v", err)
	}
	if _, err := parseAuthenticatorData(buildAuthData(testRPID, flags, 0, bytes.Repeat([]byte{1}, maxCredentialID+1), key)); err == nil {
		t.Error("a credential id longer than the specification allows was kept")
	}
	if _, err := parseAuthenticatorData(buildAuthData(testRPID, flags, 0, nil, key)); err == nil {
		t.Error("an empty credential id was kept")
	}
	big, err := cbor.Marshal(map[int][]byte{-2: bytes.Repeat([]byte{1}, maxCOSEKey)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseAuthenticatorData(buildAuthData(testRPID, flags, 0, []byte("id"), big)); err == nil {
		t.Error("a key larger than any accepted was kept")
	}
}
