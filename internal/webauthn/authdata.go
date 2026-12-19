// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// Flag bits within the authenticatorData flags byte (WebAuthn §6.1). The ED
// (extension data, 0x80) bit is not enforced — extensions may trail the
// credential public key and are simply not consumed.
const flagAttestedCredentialData = 0x40 // AT: attested credential data is present

// authenticatorData is the fixed-layout binary structure both ceremonies
// carry (WebAuthn §6.1): a 32-byte SHA-256 rpIdHash, a flags byte, a 4-byte
// big-endian signature counter, and — on a registration (AT set) — the
// attested credential data (a 16-byte AAGUID, a 2-byte big-endian credential-id
// length, the credential id, and the credential public key as a COSE_Key).
type authenticatorData struct {
	rpIDHash  []byte
	flags     byte
	signCount uint32

	// Present only when the AT flag is set (registration).
	credentialID []byte
	coseKey      []byte // the raw COSE_Key bytes, as stored in the registry
}

func (a *authenticatorData) userPresent() bool  { return a.flags&flagUserPresent != 0 }
func (a *authenticatorData) userVerified() bool { return a.flags&flagUserVerified != 0 }
func (a *authenticatorData) attestedData() bool {
	return a.flags&flagAttestedCredentialData != 0
}

// parseAuthenticatorData decodes the fixed prefix and, when the AT flag is set,
// the attested credential data. The credential public key is one CBOR item at
// the tail; extensions (the ED flag) may follow it, so its length is taken from
// how many bytes the CBOR decoder actually consumed rather than assuming it
// runs to the end.
func parseAuthenticatorData(b []byte) (*authenticatorData, error) {
	const prefix = 32 + 1 + 4
	if len(b) < prefix {
		return nil, fmt.Errorf("webauthn: authenticatorData is %d bytes, want at least %d", len(b), prefix)
	}
	ad := &authenticatorData{
		rpIDHash:  b[:32],
		flags:     b[32],
		signCount: binary.BigEndian.Uint32(b[33:37]),
	}
	rest := b[prefix:]
	if !ad.attestedData() {
		// An assertion carries no attested credential data. Trailing extension
		// bytes (ED) are permitted and ignored.
		return ad, nil
	}
	// Attested credential data: 16-byte AAGUID + 2-byte credential-id length +
	// credential id + COSE public key.
	if len(rest) < 18 {
		return nil, fmt.Errorf("webauthn: attested credential data truncated")
	}
	idLen := int(binary.BigEndian.Uint16(rest[16:18]))
	rest = rest[18:]
	if idLen == 0 || idLen > maxCredentialID {
		return nil, fmt.Errorf("webauthn: credential id is %d bytes, want 1 to %d", idLen, maxCredentialID)
	}
	if len(rest) < idLen {
		return nil, fmt.Errorf("webauthn: credential id length %d exceeds remaining %d bytes", idLen, len(rest))
	}
	ad.credentialID = rest[:idLen]
	rest = rest[idLen:]

	// The credential public key is the next CBOR item; decode exactly one item
	// and record its byte length so any following extension map is not folded
	// into the stored key.
	dec := cbor.NewDecoder(bytes.NewReader(rest))
	var raw cbor.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("webauthn: credential public key: %w", err)
	}
	if dec.NumBytesRead() > maxCOSEKey {
		return nil, fmt.Errorf("webauthn: credential public key is %d bytes, more than any key this accepts", dec.NumBytesRead())
	}
	ad.coseKey = rest[:dec.NumBytesRead()]
	return ad, nil
}

// What a registration may ask the box to keep. Both are stored as they come
// and read back at every sign-in, so neither is left to the size of the
// request.
const (
	// maxCredentialID is the longest credential id the specification allows.
	maxCredentialID = 1023
	// maxCOSEKey is well over the one kind of key accepted, a P-256 point
	// with its labels, and short of anything else.
	maxCOSEKey = 256
)
