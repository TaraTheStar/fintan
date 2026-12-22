// SPDX-License-Identifier: AGPL-3.0-or-later

package seal

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestSealOpensOnlyWithItsKeyInItsPlace(t *testing.T) {
	key := NewKey()
	sealed, err := Seal(key, []byte("the kiln on Marsh Lane"), "m|c1|7|content")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("kiln")) {
		t.Fatal("the sealed value carries its words")
	}
	plain, err := Open(key, sealed, "m|c1|7|content")
	if err != nil || string(plain) != "the kiln on Marsh Lane" {
		t.Fatalf("Open = %q, %v", plain, err)
	}
	if _, err := Open(NewKey(), sealed, "m|c1|7|content"); !errors.Is(err, ErrOpen) {
		t.Fatalf("another key: %v", err)
	}
	if _, err := Open(key, sealed, "m|c1|8|content"); !errors.Is(err, ErrOpen) {
		t.Fatalf("moved to another row: %v", err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := Open(key, sealed, "m|c1|7|content"); !errors.Is(err, ErrOpen) {
		t.Fatalf("altered: %v", err)
	}
	if _, err := Open(key, nil, ""); !errors.Is(err, ErrOpen) {
		t.Fatalf("empty: %v", err)
	}
}

func TestSealingTwiceGivesDifferentValues(t *testing.T) {
	key := NewKey()
	a, _ := Seal(key, []byte("same"), "x")
	b, _ := Seal(key, []byte("same"), "x")
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one value are the same bytes")
	}
}

func TestWrapOpensOnlyWithItsSecret(t *testing.T) {
	secret, key := NewKey(), NewKey()
	wrapped, err := Wrap(secret, key, "person|device")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Unwrap(secret, wrapped, "person|device")
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("Unwrap = %x, %v", got, err)
	}
	if _, err := Unwrap(NewKey(), wrapped, "person|device"); !errors.Is(err, ErrOpen) {
		t.Fatalf("another secret: %v", err)
	}
	if _, err := Unwrap(secret, wrapped, "person|other"); !errors.Is(err, ErrOpen) {
		t.Fatalf("another device's wrap: %v", err)
	}
	if _, err := Wrap([]byte("short"), key, "x"); err == nil {
		t.Fatal("a short secret was accepted")
	}
	if _, err := Unwrap(secret, wrapped[:10], "person|device"); !errors.Is(err, ErrOpen) {
		t.Fatalf("cut short: %v", err)
	}
}

func TestSealToOpensOnlyWithThePrivateHalf(t *testing.T) {
	for _, pair := range []*PrivateKey{NewPair(), v1Pair(t)} {
		sealed, err := SealTo(pair.PublicKey(), []byte("version 2 is out"), "run|c9")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := OpenWith(pair, sealed, "run|c9")
		if err != nil || string(plain) != "version 2 is out" {
			t.Fatalf("v%d: OpenWith = %q, %v", pair.Version(), plain, err)
		}
		for _, other := range []*PrivateKey{NewPair(), v1Pair(t)} {
			if _, err := OpenWith(other, sealed, "run|c9"); !errors.Is(err, ErrOpen) {
				t.Fatalf("v%d opened by another v%d pair: %v", pair.Version(), other.Version(), err)
			}
		}
		if _, err := OpenWith(pair, sealed, "run|c8"); !errors.Is(err, ErrOpen) {
			t.Fatalf("v%d: another run: %v", pair.Version(), err)
		}
		if _, err := OpenWith(pair, nil, "run|c9"); !errors.Is(err, ErrOpen) {
			t.Fatalf("v%d: empty: %v", pair.Version(), err)
		}
		back, err := ParsePrivate(pair.Bytes())
		if err != nil || back.Version() != pair.Version() {
			t.Fatalf("v%d: a stored private half does not read back: %v", pair.Version(), err)
		}
		pub, err := ParsePublic(pair.PublicKey().Bytes())
		if err != nil || !pub.Equal(back.PublicKey()) || pub.Version() != pair.Version() {
			t.Fatalf("v%d: a stored pair does not read back: %v", pair.Version(), err)
		}
		if again, err := OpenWith(back, sealed, "run|c9"); err != nil || string(again) != "version 2 is out" {
			t.Fatalf("v%d: the pair read back does not open: %q, %v", pair.Version(), again, err)
		}
	}
}

func v1Pair(t testing.TB) *PrivateKey {
	t.Helper()
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := ParsePrivate(x.Bytes())
	if err != nil || pair.Version() != 1 {
		t.Fatalf("an X25519 key read as v%d: %v", pair.Version(), err)
	}
	return pair
}

// Written by fintan v1.2, before there was a version 2. It has to open as
// long as there is a box that may hold one.
const (
	v1Private = "164a24ce6d097458d4b63ec753d8feaa40d0546391ead0b60effcbb57ffc2b74"
	v1Sealed  = "94f8fbe1cc3c094b943cb22836785cb88604996d603f8f5ac532adba0b175566016680da88481cdd57a3463d180d8e2b2093b18dc0a01636511da041baebd09d1ba15edfd05eb9c15260a863fb3ee5ca81e2d0c18b8ed97e93c373052d"
)

func TestAVersion1ValueStillOpens(t *testing.T) {
	raw, _ := hex.DecodeString(v1Private)
	sealed, _ := hex.DecodeString(v1Sealed)
	priv, err := ParsePrivate(raw)
	if err != nil || priv.Version() != 1 {
		t.Fatalf("ParsePrivate: v%d, %v", priv.Version(), err)
	}
	plain, err := OpenWith(priv, sealed, "run|c1")
	if err != nil || string(plain) != "a run key written by fintan v1.2" {
		t.Fatalf("OpenWith = %q, %v", plain, err)
	}
}

func TestANewPairIsVersion2(t *testing.T) {
	pair := NewPair()
	if pair.Version() != 2 || pair.PublicKey().Version() != 2 {
		t.Fatalf("a new pair is v%d", pair.Version())
	}
	sealed, err := SealTo(pair.PublicKey(), []byte("x"), "b")
	if err != nil {
		t.Fatal(err)
	}
	if sealed[0] != 2 {
		t.Fatalf("a value sealed to a new pair leads with %d", sealed[0])
	}
}

// Altering either half of what was sent, or the rest, and the value does
// not open.
func TestSealToRefusesEitherHalfAltered(t *testing.T) {
	pair := NewPair()
	sealed, err := SealTo(pair.PublicKey(), []byte("the kiln on Marsh Lane"), "run|c3")
	if err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]int{
		"version":    0,
		"X25519":     1 + 5,
		"ML-KEM":     1 + pubSize + 500,
		"ML-KEM end": v2Head - 1,
		"the value":  len(sealed) - 1,
	} {
		bad := bytes.Clone(sealed)
		bad[at] ^= 1
		if _, err := OpenWith(pair, bad, "run|c3"); !errors.Is(err, ErrOpen) {
			t.Fatalf("%s altered: %v", name, err)
		}
	}
	if _, err := OpenWith(pair, sealed[:v2Head], "run|c3"); !errors.Is(err, ErrOpen) {
		t.Fatalf("cut short: %v", err)
	}
}

// Either half of the private key alone opens nothing: a pair that shares
// one of its two keys with the right one is refused.
func TestSealToNeedsBothHalves(t *testing.T) {
	pair, other := NewPair(), NewPair()
	sealed, err := SealTo(pair.PublicKey(), []byte("x"), "b")
	if err != nil {
		t.Fatal(err)
	}
	for name, half := range map[string]*PrivateKey{
		"X25519 alone": {x: pair.x, m: other.m},
		"ML-KEM alone": {x: other.x, m: pair.m},
	} {
		if _, err := OpenWith(half, sealed, "b"); !errors.Is(err, ErrOpen) {
			t.Fatalf("%s opened it: %v", name, err)
		}
	}
}

func TestParseRefusesWhatIsNotAKey(t *testing.T) {
	pair := NewPair()
	pub, priv := pair.PublicKey().Bytes(), pair.Bytes()
	for _, b := range [][]byte{nil, pub[:31], pub[:len(pub)-1], append(bytes.Clone(pub), 0), append([]byte{3}, pub[1:]...)} {
		if _, err := ParsePublic(b); err == nil {
			t.Fatalf("%d bytes taken for a public key", len(b))
		}
	}
	for _, b := range [][]byte{nil, priv[:31], priv[:len(priv)-1], append([]byte{3}, priv[1:]...)} {
		if _, err := ParsePrivate(b); err == nil {
			t.Fatalf("%d bytes taken for a private key", len(b))
		}
	}
}

// A V read back from paper as a U is still the key.
func TestARecoveryKeyTakesUForV(t *testing.T) {
	words := recoveryAlphabet.EncodeToString(bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef}, recoveryBytes/4))
	if !strings.Contains(words, "V") {
		t.Fatalf("%q has no V to stand a U in for", words)
	}
	want, _ := recoveryAlphabet.DecodeString(words)
	got, err := ParseRecoveryKey(strings.ReplaceAll(words, "V", "u"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("with U for V: %x, %v; want %x", got, err, want)
	}
}

func TestARecoveryKeyReadsBackAsTyped(t *testing.T) {
	words := NewRecoveryKey()
	if len(strings.Split(words, "-")) != 8 {
		t.Fatalf("recovery key %q is not eight groups", words)
	}
	want, err := ParseRecoveryKey(words)
	if err != nil {
		t.Fatal(err)
	}
	typed := strings.ToLower(strings.ReplaceAll(words, "-", " "))
	typed = strings.NewReplacer("0", "o", "1", "l").Replace(typed)
	got, err := ParseRecoveryKey("  " + typed + "\n")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("typed loosely: %x, %v; want %x", got, err, want)
	}
	if NewRecoveryKey() == words {
		t.Fatal("two recovery keys are the same")
	}
	for _, bad := range []string{"", "ABCD", words + "-ABCD", "!!!!-!!!!"} {
		if _, err := ParseRecoveryKey(bad); err == nil {
			t.Fatalf("%q was taken for a recovery key", bad)
		}
	}
}
