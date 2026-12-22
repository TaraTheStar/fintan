// SPDX-License-Identifier: AGPL-3.0-or-later

package seal

import (
	"bytes"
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
	pair := NewPair()
	sealed, err := SealTo(pair.PublicKey(), []byte("version 2 is out"), "run|c9")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := OpenWith(pair, sealed, "run|c9")
	if err != nil || string(plain) != "version 2 is out" {
		t.Fatalf("OpenWith = %q, %v", plain, err)
	}
	if _, err := OpenWith(NewPair(), sealed, "run|c9"); !errors.Is(err, ErrOpen) {
		t.Fatalf("another pair: %v", err)
	}
	if _, err := OpenWith(pair, sealed, "run|c8"); !errors.Is(err, ErrOpen) {
		t.Fatalf("another run: %v", err)
	}
	back, err := ParsePrivate(pair.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublic(pair.PublicKey().Bytes())
	if err != nil || !pub.Equal(back.PublicKey()) {
		t.Fatalf("a stored pair does not read back: %v", err)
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
