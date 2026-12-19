// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"fmt"
)

// Assertion is a WebAuthn get() response to verify: the raw authenticatorData
// and collected clientDataJSON bytes exactly as signed, plus the ASN.1 ECDSA
// signature over them.
type Assertion struct {
	AuthenticatorData []byte
	ClientDataJSON    []byte
	Signature         []byte
}

// VerifyAssertion checks a get() assertion against the stored COSE public key
// and the values the daemon issued (exp), and enforces the clone-detection rule
// against storedCount. On success it returns the sign count to persist.
//
// The order is the WebAuthn §7.2 order, cheapest checks first: clientData
// (type, challenge, origin), then rpIdHash, the User Present flag, the
// clone-detection counter, and finally the signature — the one expensive
// operation, reached only once everything cheap has passed.
func VerifyAssertion(a Assertion, coseKey []byte, storedCount uint32, exp Expected) (newCount uint32, err error) {
	if err := checkClientData(a.ClientDataJSON, "webauthn.get", exp); err != nil {
		return 0, err
	}
	ad, err := parseAuthenticatorData(a.AuthenticatorData)
	if err != nil {
		return 0, err
	}
	if err := checkRPIDHash(ad.rpIDHash, exp.RPID); err != nil {
		return 0, err
	}
	if !ad.userPresent() {
		return 0, fmt.Errorf("webauthn: User Present flag not set")
	}
	if exp.RequireUserVerification && !ad.userVerified() {
		return 0, fmt.Errorf("webauthn: User Verified flag not set")
	}
	if err := checkSignCount(storedCount, ad.signCount); err != nil {
		return 0, err
	}
	pub, err := parseCOSEKey(coseKey)
	if err != nil {
		return 0, err
	}
	if !verifySignature(pub, a.AuthenticatorData, a.ClientDataJSON, a.Signature) {
		return 0, fmt.Errorf("webauthn: assertion signature is invalid")
	}
	return ad.signCount, nil
}

// Registration is the result of verifying a create() response: the enrolled
// credential's id, its COSE public key (stored verbatim as the device's
// public_key), and the initial sign count.
type Registration struct {
	CredentialID []byte
	COSEKey      []byte
	SignCount    uint32
}

// VerifyRegistration verifies a create() response enrolled with "none"
// attestation. It checks clientData (type, challenge,
// origin), rpIdHash, and the User Present flag, then extracts the credential id
// and public key from the attested credential data. The attestation statement
// is deliberately not examined: we trust the enrolment channel (a link made
// on the box or by somebody signed in), not the authenticator's
// manufacturer, so only "none" is
// accepted — a self-attesting or basic-attestation object is refused rather
// than parsed with machinery we do not carry.
func VerifyRegistration(attestationObject, clientDataJSON []byte, exp Expected) (*Registration, error) {
	att, err := parseAttestationObject(attestationObject)
	if err != nil {
		return nil, err
	}
	if att.Fmt != "none" {
		return nil, fmt.Errorf("webauthn: attestation format %q is not accepted; enrol with \"none\" attestation", att.Fmt)
	}
	if err := checkClientData(clientDataJSON, "webauthn.create", exp); err != nil {
		return nil, err
	}
	ad, err := parseAuthenticatorData(att.AuthData)
	if err != nil {
		return nil, err
	}
	if err := checkRPIDHash(ad.rpIDHash, exp.RPID); err != nil {
		return nil, err
	}
	if !ad.userPresent() {
		return nil, fmt.Errorf("webauthn: User Present flag not set")
	}
	if exp.RequireUserVerification && !ad.userVerified() {
		return nil, fmt.Errorf("webauthn: User Verified flag not set")
	}
	if !ad.attestedData() || len(ad.credentialID) == 0 || len(ad.coseKey) == 0 {
		return nil, fmt.Errorf("webauthn: registration carries no attested credential data")
	}
	// The public key must parse as our one supported shape; reject at enrol
	// time so an unusable key never reaches the registry.
	if _, err := parseCOSEKey(ad.coseKey); err != nil {
		return nil, err
	}
	return &Registration{
		CredentialID: ad.credentialID,
		COSEKey:      ad.coseKey,
		SignCount:    ad.signCount,
	}, nil
}

// verifySignature checks an ES256 signature over authenticatorData ‖
// SHA-256(clientDataJSON) — the WebAuthn signature base (§7.2). The signature
// is ASN.1 DER, so crypto/ecdsa.VerifyASN1 parses it directly.
func verifySignature(pub *ecdsa.PublicKey, authData, clientDataJSON, sig []byte) bool {
	clientHash := sha256.Sum256(clientDataJSON)
	signed := make([]byte, 0, len(authData)+len(clientHash))
	signed = append(signed, authData...)
	signed = append(signed, clientHash[:]...)
	digest := sha256.Sum256(signed)
	return ecdsa.VerifyASN1(pub, digest[:], sig)
}
