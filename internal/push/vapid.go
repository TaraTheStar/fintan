// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"time"
)

// b64 is unpadded base64url, the encoding of every field on this path: the
// assertion's segments, its `k` parameter, and a subscription's keys.
var b64 = base64.RawURLEncoding

// Subject is the contact a push service is shown with every message
// (RFC 8292 §2.1). It is the project and not the operator: it goes to a
// third party on every request, and is the one field there that could
// otherwise name somebody.
const Subject = "https://github.com/TaraTheStar/fintan"

// assertionLife is how long one assertion is good for. RFC 8292 §2 allows
// up to a day; one is made for each message, so a short life costs nothing
// and bounds what a captured one is worth.
const assertionLife = 6 * time.Hour

// MaxEndpoint bounds the address a browser may hand over. The push services
// in use give addresses of a few hundred bytes.
const MaxEndpoint = 1024

// Signer is the box to a push service (RFC 8292): a P-256 key pair whose
// public half goes with every message, and whose private half signs an
// assertion that the message is the box's.
//
// A browser's subscription is bound to the public half it was made under,
// so the key is made once and kept. Replacing it would leave every
// subscription on the box refused.
type Signer struct {
	key *ecdsa.PrivateKey
}

// NewKey makes a key pair for a Signer, as the PKCS #8 encoding of its
// private half, which is what the box keeps.
func NewKey() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("push: make the box's key: %w", err)
	}
	return x509.MarshalPKCS8PrivateKey(key)
}

// ParseKey reads a key NewKey made.
func ParseKey(der []byte) (*Signer, error) {
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("push: read the box's key: %w", err)
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("push: the box's key is not a P-256 key")
	}
	return &Signer{key: key}, nil
}

// PublicKey is the uncompressed point that goes as the `k` parameter, and
// that a browser is given to subscribe under.
func (s *Signer) PublicKey() ([]byte, error) {
	pub, err := s.key.PublicKey.ECDH()
	if err != nil {
		return nil, fmt.Errorf("push: the box's key is not a usable P-256 point: %w", err)
	}
	return pub.Bytes(), nil
}

// PublicKeyString is PublicKey as a browser takes it, in base64url.
func (s *Signer) PublicKeyString() (string, error) {
	pub, err := s.PublicKey()
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(pub), nil
}

// Authorization is the header that signs one POST to endpoint (RFC 8292
// §3.1): `vapid t=<assertion>, k=<public key>`.
//
// The audience is the endpoint's origin and nothing more, as the RFC asks.
// The path of an endpoint identifies the subscription, and signing it into
// the assertion would carry a browser's address in a second place.
func (s *Signer) Authorization(endpoint string, now time.Time) (string, error) {
	aud, err := audience(endpoint)
	if err != nil {
		return "", err
	}
	pub, err := s.PublicKey()
	if err != nil {
		return "", err
	}
	token, err := s.jwt(aud, now.Add(assertionLife))
	if err != nil {
		return "", err
	}
	return "vapid t=" + token + ", k=" + b64.EncodeToString(pub), nil
}

// ValidEndpoint checks the address a browser hands over: an https URL with
// a host, of a length a push service gives. Where it resolves is checked
// when a message is sent, by the guarded client.
func ValidEndpoint(endpoint string) error {
	if len(endpoint) > MaxEndpoint {
		return fmt.Errorf("push: an endpoint is at most %d bytes", MaxEndpoint)
	}
	_, err := audience(endpoint)
	return err
}

// audience reduces an endpoint to the scheme://host origin RFC 8292 §2 puts
// in the `aud` claim, and refuses one that is not https.
func audience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("push: unreadable endpoint: %w", err)
	}
	if u.Scheme != "https" {
		return "", errors.New("push: an endpoint must be https")
	}
	if u.Host == "" || u.User != nil {
		return "", errors.New("push: an endpoint needs a host and nothing before it")
	}
	return u.Scheme + "://" + u.Host, nil
}

// jwt makes the ES256 assertion. It is written out because the whole of it
// is two base64url'd JSON objects and a P-256 signature, with `alg` fixed
// rather than read from anywhere.
func (s *Signer) jwt(aud string, exp time.Time) (string, error) {
	header, err := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": exp.Unix(), "sub": Subject})
	if err != nil {
		return "", err
	}
	signing := b64.EncodeToString(header) + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, digest[:])
	if err != nil {
		return "", fmt.Errorf("push: sign the assertion: %w", err)
	}
	// JWS wants r and s side by side, 32 bytes each and padded at the front,
	// not the ASN.1 form. An unpadded number is how this fails, about one
	// signature in 256.
	sig := make([]byte, 64)
	padInto(sig[:32], r)
	padInto(sig[32:], sv)
	return signing + "." + b64.EncodeToString(sig), nil
}

// padInto writes n right-aligned into dst, zero-filling the front.
func padInto(dst []byte, n *big.Int) {
	b := n.Bytes()
	copy(dst[len(dst)-len(b):], b)
}
