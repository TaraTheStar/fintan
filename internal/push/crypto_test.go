// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"bytes"
	"crypto/ecdh"
	"testing"

	"github.com/TaraTheStar/fintan/internal/push/pushtest"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// RFC 8291 §5's worked example, verbatim. Checking against the RFC rather
// than another implementation is stronger: a second implementation can be
// wrong in the same way.
const (
	katPlaintext = "When I grow up, I want to be a watermelon"
	katSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	katUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	katUAPrivate = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	katASPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	katAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	katBody      = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

// If this fails, no browser can open what the box sends, and every other test
// here would still pass.
func TestSealReproducesRFC8291Example(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, katASPrivate))
	if err != nil {
		t.Fatalf("application server key: %v", err)
	}
	got, err := seal(mustB64(t, katUAPublic), mustB64(t, katAuth), []byte(katPlaintext),
		asPriv, mustB64(t, katSalt))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if want := mustB64(t, katBody); !bytes.Equal(got, want) {
		t.Fatalf("ciphertext differs from RFC 8291 §5\n got %s\nwant %s",
			b64.EncodeToString(got), b64.EncodeToString(want))
	}
}

// The other direction against the same vector, so one mistake in derive()
// cannot make both halves agree with each other and not with browsers.
func TestOpenRecoversRFC8291Example(t *testing.T) {
	got, err := open(t, mustB64(t, katBody), mustB64(t, katUAPrivate), mustB64(t, katAuth))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if string(got) != katPlaintext {
		t.Fatalf("plaintext = %q, want %q", got, katPlaintext)
	}
}

func TestSealRoundTrips(t *testing.T) {
	ua, auth := subscriber(t)
	// A plaintext chosen to break anything that treats a body as text.
	want := []byte("fintan\x00push\ninvalid:\xff\xfe end")
	body, err := Seal(ua.PublicKey().Bytes(), auth, want)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	got, err := open(t, body, ua.Bytes(), auth)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip gave %q, want %q", got, want)
	}
}

// Two identical messages must not give identical bodies: the push service sees
// every body, and equal ones would tell it the same thing happened twice.
func TestSealIsFreshPerMessage(t *testing.T) {
	ua, auth := subscriber(t)
	a, err := Seal(ua.PublicKey().Bytes(), auth, []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Seal(ua.PublicKey().Bytes(), auth, []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same plaintext produced identical bodies")
	}
}

// A plaintext over the budget is refused, not cut.
func TestSealRefusesOverBudget(t *testing.T) {
	ua, auth := subscriber(t)
	if _, err := Seal(ua.PublicKey().Bytes(), auth, bytes.Repeat([]byte("x"), MaxPlaintext+1)); err == nil {
		t.Fatal("sealed a plaintext one byte over the budget")
	}
}

// MaxPlaintext is MaxBody less three constants, and a slip in any of them would
// show only as a browser that cannot open a long message.
func TestSealAtBudgetFitsTheCeiling(t *testing.T) {
	ua, auth := subscriber(t)
	body, err := Seal(ua.PublicKey().Bytes(), auth, bytes.Repeat([]byte("x"), MaxPlaintext))
	if err != nil {
		t.Fatalf("seal at the budget: %v", err)
	}
	if len(body) != MaxBody {
		t.Fatalf("a maximal plaintext sealed to %d bytes, want exactly %d", len(body), MaxBody)
	}
}

func TestValidateKeysRefusesMalformed(t *testing.T) {
	ua, auth := subscriber(t)
	good := ua.PublicKey().Bytes()

	offCurve := append([]byte(nil), good...)
	offCurve[40] ^= 0xff // still 65 bytes, still 0x04-prefixed, no longer a point

	compressedish := append([]byte(nil), good...)
	compressedish[0] = 0x02

	for _, tc := range []struct {
		name string
		key  []byte
		auth []byte
	}{
		{"short key", good[:64], auth},
		{"long key", append(append([]byte(nil), good...), 0), auth},
		{"not uncompressed", compressedish, auth},
		{"not on the curve", offCurve, auth},
		{"short auth", good, auth[:15]},
		{"long auth", good, append(append([]byte(nil), auth...), 0)},
		{"no auth", good, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateKeys(tc.key, tc.auth); err == nil {
				t.Fatal("accepted a malformed registration")
			}
			if _, err := Seal(tc.key, tc.auth, []byte("x")); err == nil {
				t.Fatal("Seal accepted what ValidateKeys refuses")
			}
		})
	}
}

func subscriber(t *testing.T) (*ecdh.PrivateKey, []byte) {
	t.Helper()
	b, err := pushtest.NewBrowser()
	if err != nil {
		t.Fatal(err)
	}
	return b.Priv, b.Auth
}

// open is the browser's half, from pushtest, which derives its keys afresh.
func open(t *testing.T, body, uaPrivate, authSecret []byte) ([]byte, error) {
	t.Helper()
	priv, err := ecdh.P256().NewPrivateKey(uaPrivate)
	if err != nil {
		return nil, err
	}
	return (&pushtest.Browser{Priv: priv, Auth: authSecret}).Open(body)
}
