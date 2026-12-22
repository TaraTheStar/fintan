// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import "testing"

// A target in canonical form is its own canonical form.
func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"API.GitHub.com.:443", "[::1]:80", "example.org:0443", "host:", ":443", "a..:1", "[fe80::1%eth0]:22"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, err := Normalize(s)
		if err != nil {
			return
		}
		again, err := Normalize(out)
		if err != nil || again != out {
			t.Fatalf("%q → %q → %q, %v", s, out, again, err)
		}
	})
}
