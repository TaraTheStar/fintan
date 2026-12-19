// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"fmt"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		in   string
		want string
		why  string
	}{
		{"api.github.com:443", "api.github.com:443", "the ordinary form passes through"},
		{"API.GitHub.COM:443", "api.github.com:443", "DNS is case-insensitive, so the case cannot be a bypass"},
		{"api.github.com.:443", "api.github.com:443", "one trailing dot is the fully-qualified spelling of the same name"},
		{"  api.github.com:443  ", "api.github.com:443", "surrounding whitespace in a hand-typed grant"},
		{"192.0.2.1:443", "192.0.2.1:443", "an address literal is a legal target and round-trips"},
		{"[2001:db8::1]:443", "[2001:db8::1]:443", "an IPv6 literal keeps its brackets and stays comparable"},
	}
	for _, c := range cases {
		got, err := Normalize(c.in)
		if err != nil {
			t.Errorf("Normalize(%q) errored: %v — %s", c.in, err, c.why)
			continue
		}
		if got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q — %s", c.in, got, c.want, c.why)
		}
	}
}

func TestNormalizeRejects(t *testing.T) {
	cases := []struct {
		in  string
		why string
	}{
		{"api.github.com", "no port: a grant that names no port opens no port"},
		{"", "empty is not a target"},
		{":443", "no host"},
		{"api.github.com:", "no port"},
		{"api.github.com:https", "a named port would be a second spelling of one port"},
		{"api.github.com:0", "port 0 is not a service"},
		{"api.github.com:65536", "out of range"},
		{"api.github.com:44a3", "a non-numeric port"},
		{"api.github.com..:443", "a doubled trailing dot is malformed, not a politer FQDN"},
	}
	for _, c := range cases {
		if got, err := Normalize(c.in); err == nil {
			t.Errorf("Normalize(%q) = %q with no error, want a refusal — %s", c.in, got, c.why)
		}
	}
}

// A malformed grant entry must close its target, never open one. This is the
// fail-closed backstop behind authoring-time validation: NewPolicy drops what it
// cannot read, and the check is that dropping is what actually happens rather
// than the entry surviving in some looser form.
func TestMalformedGrantEntryOpensNothing(t *testing.T) {
	p := NewPolicy([]string{"api.github.com", "", "not a target", "api.github.com:443"})
	if !p.Permits("api.github.com:443") {
		t.Error("the one well-formed target was lost")
	}
	for _, bad := range []string{"api.github.com", "api.github.com:80", "not a target", ""} {
		if p.Permits(bad) {
			t.Errorf("a malformed grant entry opened %q", bad)
		}
	}
	if got := p.Targets(); len(got) != 1 {
		t.Errorf("Targets() = %v, want just the one well-formed target", got)
	}
}

// The zero Policy must permit nothing. A Policy that was never given a grant is
// not a Policy that permits everything — the direction a forgotten
// initialisation falls in is the whole question.
func TestZeroPolicyPermitsNothing(t *testing.T) {
	var p Policy
	if !p.Empty() {
		t.Error("the zero Policy does not report Empty")
	}
	for _, target := range []string{"api.github.com:443", "localhost:80", ""} {
		if p.Permits(target) {
			t.Errorf("the zero Policy permitted %q", target)
		}
	}
}

// TestPolicyPermitsOnlyExactTargets — the negative control for the matcher.
//
// Permits is only worth anything if "true" means "this exact target was
// granted". The failure that matters is the permissive one: a suffix rule, a
// port wildcard, or a prefix match would each let a box reach something the
// person never opened, and each is an easy accident to write. So rather than
// trust a handful of hand-picked cases, this generates a corpus of near misses
// around a granted target — the neighbours a bug would actually leak to — and
// requires every one of them to be refused.
//
// The `want: true` rows are the positive control: without them a Permits that
// simply returned false always would pass this test, which would make the whole
// thing vacuous.
func TestPolicyPermitsOnlyExactTargets(t *testing.T) {
	const granted = "api.github.com:443"
	p := NewPolicy([]string{granted})

	cases := []struct {
		target string
		want   bool
		why    string
	}{
		{granted, true, "the granted target itself"},
		{"API.GITHUB.COM:443", true, "case is not a distinction in DNS"},
		{"api.github.com.:443", true, "the fully-qualified spelling of the same name"},

		{"api.github.com:80", false, "same host, different port — a port wildcard would leak here"},
		{"api.github.com:4430", false, "a port prefix match would leak here"},
		{"api.github.co:443", false, "one character different, which is the negative control"},
		{"api.github.como:443", false, "one character longer"},
		{"pi.github.com:443", false, "one character shorter"},
		{"evil.api.github.com:443", false, "a subdomain of the granted name is a different host"},
		{"api.github.com.evil.test:443", false, "the classic suffix-match attack: the granted name as a prefix"},
		{"github.com:443", false, "the parent domain — a suffix rule would leak here"},
		{"evilapi.github.com:443", false, "a substring match would leak here"},
		{"140.82.121.6:443", false, "the address the name resolves to is not the name"},
		{"localhost:443", false, "not granted"},
		{"", false, "the empty target"},
		{"api.github.com", false, "portless: not the granted target"},
	}
	for _, c := range cases {
		if got := p.Permits(c.target); got != c.want {
			t.Errorf("Permits(%q) = %v, want %v — %s", c.target, got, c.want, c.why)
		}
	}

	// The generated half: no single-character mutation of the granted target
	// may be permitted, save the ones normalisation deliberately unifies.
	const alphabet = "abcdefgz.-0139:"
	mutations := 0
	for i := 0; i <= len(granted); i++ {
		for _, r := range alphabet {
			variants := []string{
				granted[:i] + string(r) + granted[i:], // insertion
			}
			if i < len(granted) {
				variants = append(variants,
					granted[:i]+string(r)+granted[i+1:], // substitution
					granted[:i]+granted[i+1:],           // deletion
				)
			}
			for _, v := range variants {
				mutations++
				// Skip the mutations that are the same name by the rules
				// Normalize states: they are supposed to be permitted.
				if n, err := Normalize(v); err == nil && n == granted {
					continue
				}
				if p.Permits(v) {
					t.Errorf("Permits(%q) = true; a mutation of the granted target must be refused", v)
				}
			}
		}
	}
	if mutations < 500 {
		t.Errorf("only %d mutations generated; the sweep is too thin to prove anything", mutations)
	}
}

// A grant of several targets opens each of them and still nothing else — the
// per-target check must not degrade into "any of the granted hosts on any of
// the granted ports".
func TestPolicyDoesNotCrossProductHostsAndPorts(t *testing.T) {
	p := NewPolicy([]string{"a.example:443", "b.example:8080"})
	for _, want := range []string{"a.example:443", "b.example:8080"} {
		if !p.Permits(want) {
			t.Errorf("granted target %q was refused", want)
		}
	}
	for _, deny := range []string{"a.example:8080", "b.example:443"} {
		if p.Permits(deny) {
			t.Errorf("Permits(%q) = true; host and port were matched independently", deny)
		}
	}
}

func TestTargetsIsSortedAndNormalized(t *testing.T) {
	p := NewPolicy([]string{"Z.example:443", "a.example.:80"})
	got := strings.Join(p.Targets(), " ")
	if want := "a.example:80 z.example:443"; got != want {
		t.Errorf("Targets() = %q, want %q", got, want)
	}
}

func ExampleNormalize() {
	fmt.Println(func() string { s, _ := Normalize("API.GitHub.com.:443"); return s }())
	// Output: api.github.com:443
}
