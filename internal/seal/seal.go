// SPDX-License-Identifier: AGPL-3.0-or-later

// Package seal is the cryptography under sealed conversations: one way to
// seal a value under a key, one way to wrap that key under a secret a device
// holds, and one way to seal to a public key what only its private half
// opens. It holds no keys and knows nothing of who they belong to.
//
// Everything is from the standard library: AES-256-GCM for sealing, HKDF
// with SHA-256 to turn a secret into a key, and X25519 for the key pair.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
)

// KeySize is the size of every symmetric key here.
const KeySize = 32

// version leads every sealed value, so the way values are sealed can change
// without guessing at what an old one is.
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

// NewPair makes a key pair. The box writes to the public half with nobody
// there; only the private half, itself sealed under the data key, reads.
func NewPair() *ecdh.PrivateKey {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic("seal: no randomness: " + err.Error())
	}
	return priv
}

// ParsePublic reads a stored public key.
func ParsePublic(b []byte) (*ecdh.PublicKey, error) { return ecdh.X25519().NewPublicKey(b) }

// ParsePrivate reads a private key once it has been opened.
func ParsePrivate(b []byte) (*ecdh.PrivateKey, error) { return ecdh.X25519().NewPrivateKey(b) }

// shared is the key two halves of an exchange agree on. Both public keys
// go into it, so the result belongs to this sender and this receiver.
func shared(secret []byte, sender, receiver *ecdh.PublicKey) ([]byte, error) {
	salt := append(append([]byte{}, sender.Bytes()...), receiver.Bytes()...)
	return derive(secret, salt, "fintan seal to")
}

// SealTo encrypts plain so that only the private half of pub opens it. A
// key pair is made for the one value and its private half thrown away.
func SealTo(pub *ecdh.PublicKey, plain []byte, bound string) ([]byte, error) {
	once := NewPair()
	secret, err := once.ECDH(pub)
	if err != nil {
		return nil, err
	}
	k, err := shared(secret, once.PublicKey(), pub)
	if err != nil {
		return nil, err
	}
	sealed, err := Seal(k, plain, bound)
	if err != nil {
		return nil, err
	}
	return append(once.PublicKey().Bytes(), sealed...), nil
}

// OpenWith is the reverse of SealTo.
func OpenWith(priv *ecdh.PrivateKey, sealed []byte, bound string) ([]byte, error) {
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
	k, err := shared(secret, once, priv.PublicKey())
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
