// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// COSE identifiers for the one key shape a fintan passkey ever uses (RFC 9052 /
// RFC 8152): key type EC2, algorithm ES256, curve P-256. Any other combination
// is refused — narrowing to a single algorithm is a security property, not a
// limitation.
const (
	coseKeyTypeEC2 = 2  // kty
	coseAlgES256   = -7 // alg
	coseCurveP256  = 1  // crv
)

// coseEC2Key is a COSE_Key map (RFC 9052 §7) decoded by its integer labels.
// fxamacker/cbor ignores any labels not named here, so an authenticator that
// adds optional entries still parses.
type coseEC2Key struct {
	Kty int    `cbor:"1,keyasint"`
	Alg int    `cbor:"3,keyasint"`
	Crv int    `cbor:"-1,keyasint"`
	X   []byte `cbor:"-2,keyasint"`
	Y   []byte `cbor:"-3,keyasint"`
}

// parseCOSEKey decodes a COSE EC2/ES256/P-256 public key into an
// *ecdsa.PublicKey. It rejects any other key type, algorithm, or curve, and
// validates that (x, y) is a point on P-256 — an off-curve key is refused here,
// at parse time, rather than silently failing every later verification.
func parseCOSEKey(coseKey []byte) (*ecdsa.PublicKey, error) {
	var k coseEC2Key
	if err := cbor.Unmarshal(coseKey, &k); err != nil {
		return nil, fmt.Errorf("webauthn: bad COSE key: %w", err)
	}
	if k.Kty != coseKeyTypeEC2 {
		return nil, fmt.Errorf("webauthn: COSE key type = %d, want EC2 (%d)", k.Kty, coseKeyTypeEC2)
	}
	if k.Alg != coseAlgES256 {
		return nil, fmt.Errorf("webauthn: COSE alg = %d, want ES256 (%d)", k.Alg, coseAlgES256)
	}
	if k.Crv != coseCurveP256 {
		return nil, fmt.Errorf("webauthn: COSE curve = %d, want P-256 (%d)", k.Crv, coseCurveP256)
	}
	if len(k.X) != 32 || len(k.Y) != 32 {
		return nil, fmt.Errorf("webauthn: COSE coordinates are %d/%d bytes, want 32/32", len(k.X), len(k.Y))
	}
	// Parsing checks the point is on P-256 and is not the point at infinity.
	// The 0x04 prefix marks an uncompressed point.
	uncompressed := append([]byte{0x04}, append(k.X, k.Y...)...)
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
	if err != nil {
		return nil, fmt.Errorf("webauthn: COSE key is not a valid P-256 point: %w", err)
	}
	return key, nil
}
