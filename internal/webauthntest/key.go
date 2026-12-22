// SPDX-License-Identifier: AGPL-3.0-or-later

// Package webauthntest is a software passkey for tests: it answers a
// registration or an assertion challenge the way an authenticator and a
// browser together would, so a test can drive the real ceremonies without
// either.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"

	"github.com/fxamacker/cbor/v2"
)

// Key is one passkey on one authenticator.
type Key struct {
	priv *ecdsa.PrivateKey
	// pq is set for a passkey that signs with ML-DSA-65, and priv then is
	// not used.
	pq *mldsa.PrivateKey
	// ID is the credential id.
	ID []byte
	// Count is the signature counter, advanced on every assertion.
	Count uint32
	// Flags overrides the authenticator flags when non-zero. The default is
	// user present and user verified.
	Flags byte
	// NoPRF makes this a passkey that gives no secret, as some security
	// keys and browsers do not.
	NoPRF bool
	// seed is what the passkey's secrets are made from. It never leaves a
	// real authenticator, and nothing here hands it out either.
	seed []byte
}

const (
	flagPresent  = 0x01
	flagVerified = 0x04
	flagAttested = 0x40
)

// New makes a passkey.
func New() *Key {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		panic(err)
	}
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		panic(err)
	}
	return &Key{priv: priv, ID: id, seed: seed}
}

// NewMLDSA makes a passkey that signs with ML-DSA-65, as an authenticator
// does that can when it is offered.
func NewMLDSA() *Key {
	k := New()
	pq, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		panic(err)
	}
	k.pq = pq
	return k
}

// Secret is what the passkey answers when asked for a secret with a salt,
// as the PRF extension has it: the same salt always gives the same secret,
// and no other passkey gives it. nil for a passkey that gives none.
func (k *Key) Secret(salt []byte) []byte {
	if k.NoPRF {
		return nil
	}
	// A browser hashes the salt under a prefix of its own before the
	// authenticator sees it, so a page cannot ask for a secret some other
	// use of the passkey depends on.
	h := sha256.Sum256(append([]byte("WebAuthn PRF\x00"), salt...))
	mac := hmac.New(sha256.New, k.seed)
	mac.Write(h[:])
	return mac.Sum(nil)
}

func (k *Key) flags() byte {
	if k.Flags != 0 {
		return k.Flags
	}
	return flagPresent | flagVerified
}

func (k *Key) cose() []byte {
	if k.pq != nil {
		out, err := cbor.Marshal(map[int]any{1: 7, 3: -49, -1: k.pq.PublicKey().Bytes()})
		if err != nil {
			panic(err)
		}
		return out
	}
	pub, err := k.priv.PublicKey.ECDH()
	if err != nil {
		panic(err)
	}
	b := pub.Bytes() // 0x04, X, Y
	out, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: b[1:33], -3: b[33:65]})
	if err != nil {
		panic(err)
	}
	return out
}

func authData(rpID string, flags byte, count uint32) []byte {
	h := sha256.Sum256([]byte(rpID))
	ad := append([]byte{}, h[:]...)
	ad = append(ad, flags)
	return binary.BigEndian.AppendUint32(ad, count)
}

func clientData(typ string, challenge []byte, origin string) []byte {
	b, err := json.Marshal(map[string]any{
		"type":        typ,
		"challenge":   base64.RawURLEncoding.EncodeToString(challenge),
		"origin":      origin,
		"crossOrigin": false,
	})
	if err != nil {
		panic(err)
	}
	return b
}

// Register answers a registration challenge, returning the attestation
// object and the client data.
func (k *Key) Register(rpID, origin string, challenge []byte) (attestationObject, clientDataJSON []byte) {
	ad := authData(rpID, k.flags()|flagAttested, k.Count)
	ad = append(ad, make([]byte, 16)...) // AAGUID
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(k.ID)))
	ad = append(ad, k.ID...)
	ad = append(ad, k.cose()...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	if err != nil {
		panic(err)
	}
	return att, clientData("webauthn.create", challenge, origin)
}

// Assert answers an assertion challenge.
func (k *Key) Assert(rpID, origin string, challenge []byte) (authenticatorData, clientDataJSON, signature []byte) {
	k.Count++
	ad := authData(rpID, k.flags(), k.Count)
	cd := clientData("webauthn.get", challenge, origin)
	ch := sha256.Sum256(cd)
	signed := append(append([]byte{}, ad...), ch[:]...)
	if k.pq != nil {
		sig, err := k.pq.Sign(rand.Reader, signed, &mldsa.Options{})
		if err != nil {
			panic(err)
		}
		return ad, cd, sig
	}
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, k.priv, digest[:])
	if err != nil {
		panic(err)
	}
	return ad, cd, sig
}
