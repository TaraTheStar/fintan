// SPDX-License-Identifier: AGPL-3.0-or-later

package seal

import (
	"bytes"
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
