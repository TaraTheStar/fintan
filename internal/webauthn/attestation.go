// SPDX-License-Identifier: AGPL-3.0-or-later

package webauthn

import (
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// attestationObject is the CBOR map a create() ceremony returns (WebAuthn
// §6.5). Only fmt and authData are read: attStmt is left as raw CBOR because a
// "none" attestation carries an empty statement we do not verify, and any other
// format is refused before the statement would matter.
type attestationObject struct {
	Fmt      string          `cbor:"fmt"`
	AttStmt  cbor.RawMessage `cbor:"attStmt"`
	AuthData []byte          `cbor:"authData"`
}

// parseAttestationObject decodes the top-level CBOR map of a registration
// response.
func parseAttestationObject(b []byte) (*attestationObject, error) {
	var att attestationObject
	if err := cbor.Unmarshal(b, &att); err != nil {
		return nil, fmt.Errorf("webauthn: bad attestationObject: %w", err)
	}
	if len(att.AuthData) == 0 {
		return nil, fmt.Errorf("webauthn: attestationObject has no authData")
	}
	return &att, nil
}
