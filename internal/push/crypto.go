// SPDX-License-Identifier: AGPL-3.0-or-later

// Package push sends Web Push messages to the browsers that asked for them:
// RFC 8291's message encryption in RFC 8188's aes128gcm content coding,
// signed for the push service with an RFC 8292 (VAPID) assertion.
//
// The body is encrypted to the browser and not merely sent over HTTPS,
// because the push service relays it and could read anything not sealed
// against it. What fintan sends is a pointer and no more (design §8.8), so
// the encryption keeps even the kind of a notice from the service.
//
// Only the standard library is used: crypto/ecdh, crypto/hkdf and
// crypto/aes are enough, and Seal is checked against RFC 8291 §5's own
// worked example.
package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
)

const (
	// MaxBody is the largest encrypted body sent. RFC 8030 §7.2 obliges a
	// push service to accept 4096 bytes and no more, and a service that
	// takes a longer body is free to cut it, which loses the GCM tag and
	// leaves a message the browser cannot open.
	MaxBody = 4096

	// headerLen is RFC 8188 §2.1's record header: a 16-byte salt, a 4-byte
	// record size, a 1-byte key id length, and the 65-byte uncompressed
	// P-256 point that is the key id.
	headerLen = 16 + 4 + 1 + 65
	// overhead is what a plaintext costs on top of itself: the header, the
	// 1-byte padding delimiter, and AES-GCM's 16-byte tag.
	overhead = headerLen + 1 + 16

	// MaxPlaintext is what is left for the message itself.
	MaxPlaintext = MaxBody - overhead

	// authLen is RFC 8291's auth secret: 16 bytes, exactly.
	authLen = 16
	// keyLen is an uncompressed X9.62 P-256 point: 0x04 and two 32-byte
	// coordinates.
	keyLen = 65
	// recordSize is the record size the header declares. RFC 8188 §2.1 only
	// needs it to cover the records that follow; 4096 is what the RFC's own
	// example uses and what browsers expect.
	recordSize = 4096
)

// Seal encrypts plaintext for one browser under RFC 8291 and returns the
// whole aes128gcm body of RFC 8188 §2, header and one record, ready to be
// the body of a POST to that browser's endpoint.
//
// p256dh is the browser's uncompressed public key and authSecret its 16
// random bytes, both from its subscription. A key pair is made for each
// message, so each body's key agreement is fresh; its public half travels
// in the header as the key id, and the browser needs nothing beyond its own
// private key to open it.
//
// A plaintext over MaxPlaintext is refused, not cut: what may be dropped
// and still mean something is for the caller that wrote it.
func Seal(p256dh, authSecret, plaintext []byte) ([]byte, error) {
	if err := ValidateKeys(p256dh, authSecret); err != nil {
		return nil, err
	}
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("push: %d bytes of plaintext is over the %d a 4096-byte body allows",
			len(plaintext), MaxPlaintext)
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("push: key for one message: %w", err)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("push: salt: %w", err)
	}
	return seal(p256dh, authSecret, plaintext, asPriv, salt)
}

// seal is Seal with its two random inputs given, so RFC 8291 §5's worked
// example can be replayed exactly. Only the tests call it.
func seal(p256dh, authSecret, plaintext []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	uaPub, err := ecdh.P256().NewPublicKey(p256dh)
	if err != nil {
		return nil, fmt.Errorf("push: browser key: %w", err)
	}
	shared, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, fmt.Errorf("push: ecdh: %w", err)
	}
	asPublic := asPriv.PublicKey().Bytes()

	cek, nonce, err := derive(shared, authSecret, salt, p256dh, asPublic)
	if err != nil {
		return nil, err
	}
	gcm, err := gcmFor(cek)
	if err != nil {
		return nil, err
	}
	// One record, so the padding delimiter is 0x02, "last record" (RFC 8188
	// §2). A 0x01 would tell the browser to expect another.
	padded := make([]byte, 0, len(plaintext)+1)
	padded = append(padded, plaintext...)
	padded = append(padded, 0x02)
	record := gcm.Seal(nil, nonce, padded, nil)

	body := make([]byte, 0, headerLen+len(record))
	body = append(body, salt...)
	body = binary.BigEndian.AppendUint32(body, recordSize)
	body = append(body, byte(len(asPublic)))
	body = append(body, asPublic...)
	body = append(body, record...)
	if len(body) > MaxBody {
		// Unreachable given the check on MaxPlaintext, and kept: a slip in the
		// constants above would otherwise show only as a browser that cannot
		// open what it is sent.
		return nil, fmt.Errorf("push: sealed body is %d bytes, over the %d allowed", len(body), MaxBody)
	}
	return body, nil
}

// derive runs RFC 8291 §3.4's key derivation and then RFC 8188 §2.2's, in
// that order, giving the content encryption key and the nonce.
//
// The two stages stay apart on purpose. The first mixes in the auth secret,
// which the push service never sees, and binds the result to both public
// keys, so a body sealed for one browser cannot be replayed at another. The
// second is ordinary aes128gcm content coding and knows nothing of push.
func derive(shared, authSecret, salt, uaPublic, asPublic []byte) (cek, nonce []byte, err error) {
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, nil, err
	}
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPublic)+len(asPublic))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPublic...)
	keyInfo = append(keyInfo, asPublic...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	if nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12); err != nil {
		return nil, nil, err
	}
	return cek, nonce, nil
}

func gcmFor(cek []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// ValidateKeys checks a subscription's two keys. It is called when a
// browser subscribes, while somebody is there to be told, so that a key
// that would fail every message is never kept.
//
// NewPublicKey is what decides the key: it refuses a point that is not on
// P-256, which a check of the length alone would let through.
func ValidateKeys(p256dh, authSecret []byte) error {
	if len(p256dh) != keyLen {
		return fmt.Errorf("push: a browser key is %d bytes of uncompressed P-256 point, not %d", keyLen, len(p256dh))
	}
	if p256dh[0] != 0x04 {
		return fmt.Errorf("push: a browser key must be uncompressed (0x04), not 0x%02x", p256dh[0])
	}
	if _, err := ecdh.P256().NewPublicKey(p256dh); err != nil {
		return fmt.Errorf("push: a browser key is not a point on P-256: %w", err)
	}
	if len(authSecret) != authLen {
		return fmt.Errorf("push: an auth secret is %d bytes, not %d", authLen, len(authSecret))
	}
	return nil
}
