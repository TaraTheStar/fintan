// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import "testing"

// A host, SSH host or link in the form the box keeps is its own form, so a
// grant compared against it matches what it was written as.
func FuzzNormalizeHost(f *testing.F) {
	for _, s := range []string{"example.org", "API.GitHub.com.", "https://example.org/", "example.org:0443", "[::1]:22", "*.example.org", "a b", "git@github.com"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for name, norm := range map[string]func(string) (string, error){"host": NormalizeHost, "ssh": NormalizeSSHHost} {
			out, err := norm(s)
			if err != nil {
				continue
			}
			again, err := norm(out)
			if err != nil || again != out {
				t.Fatalf("%s: %q → %q → %q, %v", name, s, out, again, err)
			}
		}
	})
}

func FuzzNormalizeLink(f *testing.F) {
	for _, s := range []string{"https://example.org/cal.ics", "webcal://example.org/cal.ics", "HTTPS://Example.org:443/a?b=c#d", "http://example.org/", "example.org", "https://user:pw@example.org/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		link, host, err := NormalizeLink(s)
		if err != nil {
			return
		}
		again, host2, err := NormalizeLink(link)
		if err != nil || again != link || host2 != host {
			t.Fatalf("%q → %q (%s) → %q (%s), %v", s, link, host, again, host2, err)
		}
	})
}
