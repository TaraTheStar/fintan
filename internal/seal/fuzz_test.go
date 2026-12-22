// SPDX-License-Identifier: AGPL-3.0-or-later

package seal

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"testing"
)

// Whatever is typed, a key read from it is a whole key, and written out
// again it reads back the same.
func FuzzParseRecoveryKey(f *testing.F) {
	for _, s := range []string{NewRecoveryKey(), "0000-0000-0000-0000-0000-0000-0000-0000", "oooo llll iiii uuuu", "", "!!!!-!!!!"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		key, err := ParseRecoveryKey(s)
		if err != nil {
			return
		}
		if len(key) != recoveryBytes {
			t.Fatalf("%q read as %d bytes", s, len(key))
		}
		again, err := ParseRecoveryKey(recoveryAlphabet.EncodeToString(key))
		if err != nil || !bytes.Equal(again, key) {
			t.Fatalf("%q does not read back: %x, %v", s, again, err)
		}
	})
}

// Whatever a disk holds where a sealed value belongs, opening it answers
// ErrOpen or the value that was sealed, and never anything else or a panic.
func FuzzOpenWith(f *testing.F) {
	v2 := NewPair()
	x, _ := ecdh.X25519().GenerateKey(rand.Reader)
	v1, _ := ParsePrivate(x.Bytes())
	const plain, bound = "a run key", "run|c1"
	for _, pair := range []*PrivateKey{v1, v2} {
		sealed, err := SealTo(pair.PublicKey(), []byte(plain), bound)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(sealed)
		f.Add(sealed[:len(sealed)/2])
	}
	f.Add([]byte{})
	f.Add([]byte{pairV2})
	f.Fuzz(func(t *testing.T, sealed []byte) {
		for _, pair := range []*PrivateKey{v1, v2} {
			got, err := OpenWith(pair, sealed, bound)
			if err == nil && string(got) != plain {
				t.Fatalf("v%d opened %x as %q", pair.Version(), sealed, got)
			}
			if err != nil && !errors.Is(err, ErrOpen) {
				t.Fatalf("v%d: %v", pair.Version(), err)
			}
		}
	})
}
