// SPDX-License-Identifier: AGPL-3.0-or-later

// Package seal is the cryptography under sealed conversations: one way to
// seal a value under a key, one way to wrap that key under a secret a device
// holds, and one way to seal to a public key what only its private half
// opens. It holds no keys and knows nothing of who they belong to.
//
// Everything is from the standard library: AES-256-GCM for sealing, HKDF
// with SHA-256 to turn a secret into a key, and X25519 with ML-KEM-768 for
// the key pair.
package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
)

// KeySize is the size of every symmetric key here.
const KeySize = 32

// version leads every value sealed under a key, so the way values are
// sealed can change without guessing at what an old one is. A value sealed
// to a public key has a version of its own (pairV1, pairV2).
const version = 1

const (
	nonceSize = 12
	saltSize  = 16
	pubSize   = 32
)

// ErrOpen is the one answer to a value that does not open: the wrong key, a
// value moved from the row it was sealed for, or one that was altered. They
// read the same because nothing a caller does differs between them.
var ErrOpen = errors.New("seal: this cannot be opened with that key")

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("seal: no randomness: " + err.Error())
	}
	return b
}

// NewKey makes a key.
func NewKey() []byte { return random(KeySize) }

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, errors.New("seal: a key is 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plain under key. bound names where the value lives: a table,
// a row and a column. It is not secret and is not stored; Open has to be
// given the same words, so a sealed value copied into another row does not
// open there.
func Seal(key, plain []byte, bound string) ([]byte, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plain)+aead.Overhead())
	out[0] = version
	copy(out[1:], random(nonceSize))
	return aead.Seal(out, out[1:1+nonceSize], plain, []byte(bound)), nil
}

// Open is the reverse of Seal.
func Open(key, sealed []byte, bound string) ([]byte, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < 1+nonceSize+aead.Overhead() || sealed[0] != version {
		return nil, ErrOpen
	}
	plain, err := aead.Open(nil, sealed[1:1+nonceSize], sealed[1+nonceSize:], []byte(bound))
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}

// derive turns a secret into a key. The secret is whatever a device or a
// person holds: it is long and random already, so this is a derivation and
// not a slow hash, which would add nothing against a secret nobody can
// guess.
func derive(secret, salt []byte, purpose string) ([]byte, error) {
	if len(secret) < 16 {
		return nil, errors.New("seal: that secret is too short to keep anything")
	}
	return hkdf.Key(sha256.New, secret, salt, purpose, KeySize)
}

// Wrap seals a key under a secret: what a passkey gives, what a device's
// own key gives, or a recovery key.
func Wrap(secret, key []byte, bound string) ([]byte, error) {
	salt := random(saltSize)
	k, err := derive(secret, salt, "fintan wrap")
	if err != nil {
		return nil, err
	}
	sealed, err := Seal(k, key, bound)
	if err != nil {
		return nil, err
	}
	return append(salt, sealed...), nil
}

// Unwrap is the reverse of Wrap.
func Unwrap(secret, wrapped []byte, bound string) ([]byte, error) {
	if len(wrapped) < saltSize {
		return nil, ErrOpen
	}
	k, err := derive(secret, wrapped[:saltSize], "fintan wrap")
	if err != nil {
		return nil, ErrOpen
	}
	return Open(k, wrapped[saltSize:], bound)
}

// ---- sealing to a public key ----

// A person's key pair comes in two versions. Version 1 is X25519 alone.
// Version 2 is X25519 and ML-KEM-768 together, each giving a secret and
// both secrets going into the one key, so a value stays closed while either
// holds: ML-KEM against a quantum computer or a weakness found in X25519,
// X25519 against a weakness found in ML-KEM, which is young.
//
// Every pair made now is version 2. A version 1 pair is only ever read
// back, and what was sealed to it goes on opening with it, so a value
// written before version 2 existed is never lost. SealTo writes whichever
// version the public key it is given is, since that is the only one its
// private half opens.
const (
	pairV1 = 1
	pairV2 = 2
)

const (
	v2PublicSize  = 1 + pubSize + mlkem.EncapsulationKeySize768
	v2PrivateSize = 1 + pubSize + mlkem.SeedSize
	v2Head        = 1 + pubSize + mlkem.CiphertextSize768
)

// PublicKey is the half of a key pair anything can seal to.
type PublicKey struct {
	x *ecdh.PublicKey
	m *mlkem.EncapsulationKey768 // nil for version 1
}

// PrivateKey is the half that opens what was sealed to its public key.
type PrivateKey struct {
	x *ecdh.PrivateKey
	m *mlkem.DecapsulationKey768 // nil for version 1
}

// Version is 1 for a pair of X25519 alone and 2 for one with ML-KEM-768.
func (k *PublicKey) Version() int {
	if k.m == nil {
		return pairV1
	}
	return pairV2
}

// Version is 1 for a pair of X25519 alone and 2 for one with ML-KEM-768.
func (k *PrivateKey) Version() int {
	if k.m == nil {
		return pairV1
	}
	return pairV2
}

// Bytes is the public key as it is stored. A version 1 key is the 32 bytes
// of its X25519 key, as it always was; a version 2 key leads with its
// version, then X25519, then ML-KEM.
func (k *PublicKey) Bytes() []byte {
	if k.m == nil {
		return k.x.Bytes()
	}
	out := append([]byte{pairV2}, k.x.Bytes()...)
	return append(out, k.m.Bytes()...)
}

// Equal reports whether two public keys are the same key.
func (k *PublicKey) Equal(o *PublicKey) bool {
	return o != nil && bytes.Equal(k.Bytes(), o.Bytes())
}

// Bytes is the private key as it is sealed away: the same shape as its
// public key's, with ML-KEM's 64-byte seed.
func (k *PrivateKey) Bytes() []byte {
	if k.m == nil {
		return k.x.Bytes()
	}
	out := append([]byte{pairV2}, k.x.Bytes()...)
	return append(out, k.m.Bytes()...)
}

// PublicKey is the public half of this pair.
func (k *PrivateKey) PublicKey() *PublicKey {
	pub := &PublicKey{x: k.x.PublicKey()}
	if k.m != nil {
		pub.m = k.m.EncapsulationKey()
	}
	return pub
}

// NewPair makes a key pair, of version 2. The box writes to the public half
// with nobody there; only the private half, itself sealed under the data
// key, reads.
func NewPair() *PrivateKey {
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic("seal: no randomness: " + err.Error())
	}
	m, err := mlkem.GenerateKey768()
	if err != nil {
		panic("seal: no randomness: " + err.Error())
	}
	return &PrivateKey{x: x, m: m}
}

// ParsePublic reads a stored public key of either version. The two are
// told apart by length: a version 1 key is never anything but 32 bytes.
func ParsePublic(b []byte) (*PublicKey, error) {
	switch {
	case len(b) == pubSize:
		x, err := ecdh.X25519().NewPublicKey(b)
		if err != nil {
			return nil, err
		}
		return &PublicKey{x: x}, nil
	case len(b) == v2PublicSize && b[0] == pairV2:
		x, err := ecdh.X25519().NewPublicKey(b[1 : 1+pubSize])
		if err != nil {
			return nil, err
		}
		m, err := mlkem.NewEncapsulationKey768(b[1+pubSize:])
		if err != nil {
			return nil, err
		}
		return &PublicKey{x: x, m: m}, nil
	}
	return nil, errors.New("seal: that is not a public key")
}

// ParsePrivate reads a private key of either version once it has been
// opened.
func ParsePrivate(b []byte) (*PrivateKey, error) {
	switch {
	case len(b) == pubSize:
		x, err := ecdh.X25519().NewPrivateKey(b)
		if err != nil {
			return nil, err
		}
		return &PrivateKey{x: x}, nil
	case len(b) == v2PrivateSize && b[0] == pairV2:
		x, err := ecdh.X25519().NewPrivateKey(b[1 : 1+pubSize])
		if err != nil {
			return nil, err
		}
		m, err := mlkem.NewDecapsulationKey768(b[1+pubSize:])
		if err != nil {
			return nil, err
		}
		return &PrivateKey{x: x, m: m}, nil
	}
	return nil, errors.New("seal: that is not a private key")
}

// sharedV1 is the key two halves of a version 1 exchange agree on. Both
// public keys go into it, so the result belongs to this sender and this
// receiver.
func sharedV1(secret []byte, sender, receiver *ecdh.PublicKey) ([]byte, error) {
	salt := append(append([]byte{}, sender.Bytes()...), receiver.Bytes()...)
	return derive(secret, salt, "fintan seal to")
}

// sharedV2 is the key of a version 2 exchange. Both secrets are the input,
// so neither alone gives the key, and everything sent and the whole of the
// receiver's public key go in beside them, so the key belongs to this one
// exchange with this receiver.
func sharedV2(mSecret, xSecret, head []byte, receiver *PublicKey) ([]byte, error) {
	secret := append(append([]byte{}, mSecret...), xSecret...)
	salt := append(append([]byte{}, head...), receiver.Bytes()...)
	return derive(secret, salt, "fintan seal to v2")
}

// SealTo encrypts plain so that only the private half of pub opens it. A
// key pair is made for the one value and its private half thrown away.
func SealTo(pub *PublicKey, plain []byte, bound string) ([]byte, error) {
	once, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	xSecret, err := once.ECDH(pub.x)
	if err != nil {
		return nil, err
	}
	if pub.m == nil {
		k, err := sharedV1(xSecret, once.PublicKey(), pub.x)
		if err != nil {
			return nil, err
		}
		sealed, err := Seal(k, plain, bound)
		if err != nil {
			return nil, err
		}
		return append(once.PublicKey().Bytes(), sealed...), nil
	}
	mSecret, ct := pub.m.Encapsulate()
	head := make([]byte, 0, v2Head)
	head = append(head, pairV2)
	head = append(head, once.PublicKey().Bytes()...)
	head = append(head, ct...)
	k, err := sharedV2(mSecret, xSecret, head, pub)
	if err != nil {
		return nil, err
	}
	sealed, err := Seal(k, plain, bound)
	if err != nil {
		return nil, err
	}
	return append(head, sealed...), nil
}

// OpenWith is the reverse of SealTo. A private key opens only values of its
// own version.
func OpenWith(priv *PrivateKey, sealed []byte, bound string) ([]byte, error) {
	if priv.m == nil {
		return openV1(priv.x, sealed, bound)
	}
	if len(sealed) < v2Head || sealed[0] != pairV2 {
		return nil, ErrOpen
	}
	once, err := ecdh.X25519().NewPublicKey(sealed[1 : 1+pubSize])
	if err != nil {
		return nil, ErrOpen
	}
	xSecret, err := priv.x.ECDH(once)
	if err != nil {
		return nil, ErrOpen
	}
	// A ciphertext that was altered still decapsulates, to a secret nobody
	// sealed with, so it fails below with everything else that does not
	// open.
	mSecret, err := priv.m.Decapsulate(sealed[1+pubSize : v2Head])
	if err != nil {
		return nil, ErrOpen
	}
	k, err := sharedV2(mSecret, xSecret, sealed[:v2Head], priv.PublicKey())
	if err != nil {
		return nil, ErrOpen
	}
	return Open(k, sealed[v2Head:], bound)
}

func openV1(priv *ecdh.PrivateKey, sealed []byte, bound string) ([]byte, error) {
	if len(sealed) < pubSize {
		return nil, ErrOpen
	}
	once, err := ecdh.X25519().NewPublicKey(sealed[:pubSize])
	if err != nil {
		return nil, ErrOpen
	}
	secret, err := priv.ECDH(once)
	if err != nil {
		return nil, ErrOpen
	}
	k, err := sharedV1(secret, once, priv.PublicKey())
	if err != nil {
		return nil, ErrOpen
	}
	return Open(k, sealed[pubSize:], bound)
}

// ---- the recovery key ----

// A recovery key is written down by a person and typed back perhaps years
// later, so it is spelled in an alphabet with no letter that reads as
// another, in groups short enough to copy by eye.
var recoveryAlphabet = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// recoveryBytes is 160 bits: far past guessing, and eight groups of four on
// the page.
const recoveryBytes = 20

// NewRecoveryKey makes a recovery key, as the words a person keeps.
func NewRecoveryKey() string {
	s := recoveryAlphabet.EncodeToString(random(recoveryBytes))
	var b strings.Builder
	for i := 0; i < len(s); i += 4 {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(s[i : i+4])
	}
	return b.String()
}

// ParseRecoveryKey reads a recovery key as somebody typed it: in either
// case, with or without the dashes, and with the letters the alphabet
// leaves out taken for the characters they look like. U is one of them: a
// handwritten V is easily read back as a U.
func ParseRecoveryKey(typed string) ([]byte, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(typed) {
		switch r {
		case '-', ' ', '\t', '\n', '\r':
		case 'O':
			b.WriteByte('0')
		case 'I', 'L':
			b.WriteByte('1')
		case 'U':
			b.WriteByte('V')
		default:
			b.WriteRune(r)
		}
	}
	out, err := recoveryAlphabet.DecodeString(b.String())
	if err != nil || len(out) != recoveryBytes {
		return nil, errors.New("that is not a recovery key")
	}
	return out, nil
}
