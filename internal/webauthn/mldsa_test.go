// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func newMLDSA(t *testing.T) (*mldsa.PrivateKey, []byte) {
	t.Helper()
	k, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	cose, err := cbor.Marshal(map[int]any{1: coseKeyTypeAKP, 3: coseAlgMLDSA65, -1: k.PublicKey().Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	return k, cose
}

func signMLDSA(t *testing.T, k *mldsa.PrivateKey, authData, clientData []byte) []byte {
	t.Helper()
	ch := sha256.Sum256(clientData)
	sig, err := k.Sign(nil, append(append([]byte{}, authData...), ch[:]...), &mldsa.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// An ML-DSA-65 passkey registers and signs in, and each thing an attacker
// could change about its signature is refused.
func TestAnMLDSAPasskey(t *testing.T) {
	key, cose := newMLDSA(t)
	challenge := []byte("a-random-nonce-0123456789")
	exp := expected(challenge)
	exp.RequireUserVerification = true
	flags := byte(flagUserPresent | flagUserVerified)

	rad := buildAuthData(testRPID, flags|flagAttestedCredentialData, 0, []byte("cred"), cose)
	att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": rad})
	reg, err := VerifyRegistration(att, clientDataJSON(t, "webauthn.create", challenge, testOrigin), exp)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	if !bytes.Equal(reg.COSEKey, cose) || !PostQuantum(reg.COSEKey) {
		t.Fatal("the key registered is not the ML-DSA key sent")
	}

	ad := buildAuthData(testRPID, flags, 0, nil, nil)
	cd := clientDataJSON(t, "webauthn.get", challenge, testOrigin)
	sig := signMLDSA(t, key, ad, cd)
	if _, err := VerifyAssertion(Assertion{AuthenticatorData: ad, ClientDataJSON: cd, Signature: sig}, cose, 0, exp); err != nil {
		t.Fatalf("assertion: %v", err)
	}

	other, otherCOSE := newMLDSA(t)
	withContext, err := key.Sign(nil, append(append([]byte{}, ad...), func() []byte { h := sha256.Sum256(cd); return h[:] }()...), &mldsa.Options{Context: "webauthn"})
	if err != nil {
		t.Fatal(err)
	}
	flipped := bytes.Clone(sig)
	flipped[100] ^= 1
	for name, a := range map[string]struct {
		sig  []byte
		cose []byte
		cd   []byte
	}{
		"another key's signature":  {signMLDSA(t, other, ad, cd), cose, cd},
		"checked against another":  {sig, otherCOSE, cd},
		"a byte changed":           {flipped, cose, cd},
		"cut short":                {sig[:len(sig)-1], cose, cd},
		"signed with a context":    {withContext, cose, cd},
		"another challenge signed": {sig, cose, clientDataJSON(t, "webauthn.get", []byte("another-nonce-0123456789a"), testOrigin)},
		"an ES256 signature":       {sign(t, newKey(t), ad, cd), cose, cd},
	} {
		e := exp
		if name == "another challenge signed" {
			e = expected([]byte("another-nonce-0123456789a"))
			e.RequireUserVerification = true
		}
		if _, err := VerifyAssertion(Assertion{AuthenticatorData: ad, ClientDataJSON: a.cd, Signature: a.sig}, a.cose, 0, e); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if PostQuantum(encodeCOSE(t, &newKey(t).PublicKey)) {
		t.Error("an ES256 key was called post-quantum")
	}
}

// What Chromium's virtual authenticator made when offered ML-DSA-65 first:
// a registration and a sign-in, as the browser handed them to the page. It
// pins the encoding of the key and the signature to one outside maker, not
// only to the tests' own.
func TestChromiumsMLDSAPasskey(t *testing.T) {
	raw, err := os.ReadFile("testdata/chromium-mldsa65.json")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]string
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	b := func(k string) []byte {
		out, err := base64.StdEncoding.DecodeString(v[k])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	exp := Expected{Challenge: []byte("registration challenge 0123456789"), Origins: []string{v["origin"]}, RPID: "localhost", RequireUserVerification: true}
	reg, err := VerifyRegistration(b("attestationObject"), b("createClientData"), exp)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	if !PostQuantum(reg.COSEKey) {
		t.Fatal("Chromium's key was not read as ML-DSA")
	}
	exp.Challenge = []byte("assertion challenge 0123456789ab")
	a := Assertion{AuthenticatorData: b("authenticatorData"), ClientDataJSON: b("getClientData"), Signature: b("signature")}
	if _, err := VerifyAssertion(a, reg.COSEKey, reg.SignCount, exp); err != nil {
		t.Fatalf("assertion: %v", err)
	}
	a.Signature[0] ^= 1
	if _, err := VerifyAssertion(a, reg.COSEKey, reg.SignCount, exp); err == nil {
		t.Fatal("an altered signature from Chromium was accepted")
	}
}

// Whatever a registration carries as its key, reading it gives an error or
// a key, and never a panic.
func FuzzParseCOSEKey(f *testing.F) {
	k, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		f.Fatal(err)
	}
	pq, _ := cbor.Marshal(map[int]any{1: coseKeyTypeAKP, 3: coseAlgMLDSA65, -1: k.PublicKey().Bytes()})
	f.Add(pq)
	ec, _ := cbor.Marshal(map[int]any{1: coseKeyTypeEC2, 3: coseAlgES256, -1: coseCurveP256, -2: make([]byte, 32), -3: make([]byte, 32)})
	f.Add(ec)
	f.Add([]byte{0xa0})
	f.Fuzz(func(t *testing.T, b []byte) {
		k, err := parseCOSEKey(b)
		if err == nil && (k.es256 == nil) == (k.mldsa == nil) {
			t.Fatalf("%x read as a key of neither or both kinds", b)
		}
	})
}
