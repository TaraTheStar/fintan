// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/sha256"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// COSE identifiers for the two key shapes a fintan passkey may have (RFC 9052,
// RFC 9964). Any other combination is refused: each shape accepted is code
// that reads what a stranger sends.
//
// ML-DSA-65 is offered first, so an authenticator that can make one does,
// and a signature on it holds against an attack on elliptic curves. ES256 on
// P-256 is the fallback, since it is what nearly every authenticator makes.
const (
	coseKeyTypeEC2 = 2  // kty
	coseKeyTypeAKP = 7  // kty: Algorithm Key Pair, for ML-DSA
	coseAlgES256   = -7 // alg
	coseAlgMLDSA65 = -49
	coseCurveP256  = 1 // crv
)

// The algorithms a registration offers, in the order offered.
var Algorithms = []int{coseAlgMLDSA65, coseAlgES256}

// coseHead is the part of a COSE_Key (RFC 9052 §7) every key has.
// fxamacker/cbor ignores any labels not named, so an authenticator that adds
// optional entries still parses.
type coseHead struct {
	Kty int `cbor:"1,keyasint"`
	Alg int `cbor:"3,keyasint"`
}

type coseEC2Key struct {
	Crv int    `cbor:"-1,keyasint"`
	X   []byte `cbor:"-2,keyasint"`
	Y   []byte `cbor:"-3,keyasint"`
}

type coseAKPKey struct {
	Pub []byte `cbor:"-1,keyasint"`
}

// publicKey is a passkey's public key, of either shape.
type publicKey struct {
	es256 *ecdsa.PublicKey
	mldsa *mldsa.PublicKey
}

// parseCOSEKey decodes a COSE public key of one of the accepted shapes. An
// EC2 key must be a point on P-256; an ML-DSA key must be the right length.
// Both are refused here, at parse time, rather than silently failing every
// later verification.
func parseCOSEKey(coseKey []byte) (*publicKey, error) {
	var head coseHead
	if err := cbor.Unmarshal(coseKey, &head); err != nil {
		return nil, fmt.Errorf("webauthn: bad COSE key: %w", err)
	}
	switch {
	case head.Kty == coseKeyTypeEC2 && head.Alg == coseAlgES256:
		var k coseEC2Key
		if err := cbor.Unmarshal(coseKey, &k); err != nil {
			return nil, fmt.Errorf("webauthn: bad COSE key: %w", err)
		}
		if k.Crv != coseCurveP256 {
			return nil, fmt.Errorf("webauthn: COSE curve = %d, want P-256 (%d)", k.Crv, coseCurveP256)
		}
		if len(k.X) != 32 || len(k.Y) != 32 {
			return nil, fmt.Errorf("webauthn: COSE coordinates are %d/%d bytes, want 32/32", len(k.X), len(k.Y))
		}
		// Parsing checks the point is on P-256 and is not the point at
		// infinity. The 0x04 prefix marks an uncompressed point.
		uncompressed := append([]byte{0x04}, append(k.X, k.Y...)...)
		key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
		if err != nil {
			return nil, fmt.Errorf("webauthn: COSE key is not a valid P-256 point: %w", err)
		}
		return &publicKey{es256: key}, nil
	case head.Kty == coseKeyTypeAKP && head.Alg == coseAlgMLDSA65:
		var k coseAKPKey
		if err := cbor.Unmarshal(coseKey, &k); err != nil {
			return nil, fmt.Errorf("webauthn: bad COSE key: %w", err)
		}
		key, err := mldsa.NewPublicKey(mldsa.MLDSA65(), k.Pub)
		if err != nil {
			return nil, fmt.Errorf("webauthn: COSE key is not an ML-DSA-65 key: %w", err)
		}
		return &publicKey{mldsa: key}, nil
	}
	return nil, fmt.Errorf("webauthn: COSE key type %d with alg %d is not accepted; want ML-DSA-65 (%d) or ES256 (%d)",
		head.Kty, head.Alg, coseAlgMLDSA65, coseAlgES256)
}

// verify checks a signature over authenticatorData ‖ SHA-256(clientDataJSON),
// the WebAuthn signature base (§7.2). ES256 signs a SHA-256 of it, as ASN.1
// DER. ML-DSA signs it whole, with the empty context RFC 9964 requires, and
// its signature is the bytes FIPS 204 defines.
func (k *publicKey) verify(authData, clientDataJSON, sig []byte) bool {
	clientHash := sha256.Sum256(clientDataJSON)
	signed := make([]byte, 0, len(authData)+len(clientHash))
	signed = append(signed, authData...)
	signed = append(signed, clientHash[:]...)
	if k.mldsa != nil {
		return mldsa.Verify(k.mldsa, signed, sig, nil) == nil
	}
	digest := sha256.Sum256(signed)
	return ecdsa.VerifyASN1(k.es256, digest[:], sig)
}

// PostQuantum reports whether a stored COSE key is one whose signatures hold
// against an attack on elliptic curves: an ML-DSA key.
func PostQuantum(coseKey []byte) bool {
	k, err := parseCOSEKey(coseKey)
	return err == nil && k.mldsa != nil
}
