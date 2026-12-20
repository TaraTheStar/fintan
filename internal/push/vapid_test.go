// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T) *Signer {
	t.Helper()
	der, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := ParseKey(der)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// splitAuth pulls the two halves out of `vapid t=…, k=…`.
func splitAuth(t *testing.T, header string) (token, key string) {
	t.Helper()
	scheme, rest, ok := strings.Cut(header, " ")
	if !ok || scheme != "vapid" {
		t.Fatalf("authorization does not use the vapid scheme: %q", header)
	}
	for _, part := range strings.Split(rest, ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "t="):
			token = strings.TrimPrefix(part, "t=")
		case strings.HasPrefix(part, "k="):
			key = strings.TrimPrefix(part, "k=")
		}
	}
	if token == "" || key == "" {
		t.Fatalf("authorization is missing t= or k=: %q", header)
	}
	return token, key
}

// A push service takes the key from `k`, checks the assertion with it, and
// refuses the message if it does not hold. The rest is detail.
func TestAuthorizationVerifiesUnderTheKeyItGives(t *testing.T) {
	s := testSigner(t)
	header, err := s.Authorization("https://push.example/sub/ABC?x=1", time.Now())
	if err != nil {
		t.Fatalf("authorization: %v", err)
	}
	token, keyB64 := splitAuth(t, header)
	raw, err := b64.DecodeString(keyB64)
	if err != nil {
		t.Fatalf("k= is not base64url: %v", err)
	}
	if len(raw) != 65 || raw[0] != 0x04 {
		t.Fatalf("k= is %d bytes starting 0x%02x, want 65 starting 0x04", len(raw), raw[0])
	}
	if pub, _ := s.PublicKeyString(); pub != keyB64 {
		t.Fatal("k= is not the key a browser is given to subscribe under")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the assertion has %d segments, want 3", len(parts))
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("signature is not base64url: %v", err)
	}
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want exactly 64 (r and s, padded)", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&s.key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the assertion does not verify under the key it gives")
	}
}

func TestAssertionClaims(t *testing.T) {
	s := testSigner(t)
	now := time.Now()
	header, err := s.Authorization("https://push.example/sub/ABC/deep?q=1#frag", now)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := splitAuth(t, header)
	parts := strings.Split(token, ".")
	var head map[string]string
	if err := json.Unmarshal(mustB64(t, parts[0]), &head); err != nil {
		t.Fatal(err)
	}
	if head["alg"] != "ES256" || head["typ"] != "JWT" {
		t.Fatalf("header = %v, want ES256/JWT", head)
	}
	var claims struct {
		Aud string `json:"aud"`
		Sub string `json:"sub"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(mustB64(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	// The origin and nothing more: the path identifies the subscription.
	if claims.Aud != "https://push.example" {
		t.Fatalf("aud = %q, want the bare origin", claims.Aud)
	}
	// The project, never anything about the box or its operator.
	if claims.Sub != Subject || !strings.HasPrefix(claims.Sub, "https://") {
		t.Fatalf("sub = %q, want %q", claims.Sub, Subject)
	}
	if claims.Exp <= now.Unix() || claims.Exp > now.Add(24*time.Hour).Unix() {
		t.Fatalf("exp %d is not within the next day (RFC 8292 §2)", claims.Exp)
	}
}

func TestEndpointsRefused(t *testing.T) {
	s := testSigner(t)
	for _, endpoint := range []string{
		"",
		"not-a-url",
		"http://push.example/sub",
		"ftp://push.example/sub",
		"https:///nohost",
		"https://user@push.example/sub",
		"javascript:alert(1)",
		"https://push.example/" + strings.Repeat("a", MaxEndpoint),
	} {
		if err := ValidEndpoint(endpoint); err == nil {
			t.Errorf("accepted %q", endpoint)
		}
		if len(endpoint) <= MaxEndpoint {
			if _, err := s.Authorization(endpoint, time.Now()); err == nil {
				t.Errorf("signed for %q", endpoint)
			}
		}
	}
	if err := ValidEndpoint("https://fcm.googleapis.com/fcm/send/abc:def"); err != nil {
		t.Errorf("refused an ordinary endpoint: %v", err)
	}
}

// The key read back is the key that was made: a subscription is bound to it.
func TestKeyRoundTrips(t *testing.T) {
	der, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a, err := ParseKey(der)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseKey(der)
	if err != nil {
		t.Fatal(err)
	}
	pa, _ := a.PublicKeyString()
	pb, _ := b.PublicKeyString()
	if pa != pb {
		t.Fatal("the same key read twice gives two public keys")
	}
	if _, err := ParseKey([]byte("not a key")); err == nil {
		t.Fatal("read a key out of nothing")
	}
}
