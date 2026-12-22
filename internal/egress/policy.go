// SPDX-License-Identifier: AGPL-3.0-or-later

// Package egress is the host-side broker a container reaches the network
// through. Without it the hosts a person allowed would be a list that
// nothing reads.
//
// The broker is an HTTP proxy speaking CONNECT, not a packet filter, and that
// follows from one fact: the allowlist is written in *names*.
// `api.github.com:443` is a name, and a name is not a
// place — it resolves today to a rotating set of addresses, and any host
// sharing an address with an allowed one would be allowed too. The name exists
// on the wire in exactly one place a host process can read: the CONNECT line of
// a proxy handshake. So enforcement sits where the name is.
//
// This file is the pure half — the decision, with no sockets in it. broker.go
// is the transport. The split is deliberate: the same policy serves two
// consumers with two transports (a box's CONNECT tunnel and the daemon's own
// outbound calls), so "what may this container reach"
// is answered in one place and cannot drift between them.
package egress

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// Policy is the set of host:ports one container may reach: the hosts it was
// granted, and nothing else. The zero Policy permits nothing, which is the
// posture fintan wants a forgotten initialisation to fall into: a Policy that
// was never given a grant is not a Policy that permits everything.
type Policy struct {
	allowed map[string]struct{}
}

// NewPolicy builds the decision for one container from the hosts it was
// granted. Entries that cannot be read as host:port are dropped rather than
// silently widening anything — they can never match a normalised request, so a
// malformed grant closes that target instead of opening it. Authoring-time
// validation is where a malformed target should be caught and named;
// this is the fail-closed backstop.
func NewPolicy(targets []string) Policy {
	p := Policy{allowed: make(map[string]struct{}, len(targets))}
	for _, t := range targets {
		norm, err := Normalize(t)
		if err != nil {
			continue
		}
		p.allowed[norm] = struct{}{}
	}
	return p
}

// Permits reports whether target — the authority from a CONNECT line — is in
// the grant. Matching is **exact on the normalised form**, never by suffix and
// never by wildcard: `api.github.com:443` opens that host on that port and
// nothing else. No `.github.com` subdomain rule, because a grant that opens one
// name should not quietly open every name beneath it, and no port wildcard,
// because a grant naming :443 has said which service it means.
//
// Both sides are normalised (see Normalize), so the case of the request cannot be
// used to slip past a grant written in lower case.
func (p Policy) Permits(target string) bool {
	norm, err := Normalize(target)
	if err != nil {
		return false
	}
	_, ok := p.allowed[norm]
	return ok
}

// Targets returns the permitted host:ports in a stable order. For journal lines
// and operator-facing errors: an egress target is a name, so it is safe to log,
// by the same rule that makes a secret *reference* loggable and a secret value
// never.
func (p Policy) Targets() []string {
	out := make([]string, 0, len(p.allowed))
	for t := range p.allowed {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Empty reports whether this policy opens nothing at all. The caller uses it to
// keep one invariant true: a container granted nothing gets no broker
// socket, no network and no forwarder — it gets --network=none.
func (p Policy) Empty() bool { return len(p.allowed) == 0 }

// Normalize renders a host:port target in the one canonical form both the grant
// and the request are compared in. It is the whole of fintan's answer to "are
// these two the same target", so what it does and does not do both matter:
//
//   - **The host is lower-cased.** DNS is case-insensitive, so `API.GitHub.com`
//     and `api.github.com` are one name; comparing them raw would let a box
//     reach an allowed host by shouting at it.
//   - **One trailing dot is stripped.** `api.github.com.` is the same name in
//     fully-qualified form, and resolvers treat it as such.
//   - **The port is compared as written**, after a numeric check. There is no
//     default: a grant says :443 or it does not open 443.
//   - **Nothing else is canonicalised.** In particular no Unicode/punycode
//     folding and no resolution — an IDN homograph is a *different name* here,
//     and resolving would be exactly the name-to-place mistake the package
//     comment rejects.
//
// An address literal round-trips through SplitHostPort/JoinHostPort, so an IPv6
// target keeps its brackets and stays comparable.
func Normalize(target string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return "", fmt.Errorf("egress target %q is not host:port: %w", target, err)
	}
	if host == "" {
		return "", fmt.Errorf("egress target %q names no host", target)
	}
	// SplitHostPort takes anything between brackets as the host, so what it
	// gives is checked: a name, or an address with colons in it.
	if !hostChars(host) {
		return "", fmt.Errorf("egress target %q is not a host name or address", target)
	}
	if !numericPort(port) {
		return "", fmt.Errorf("egress target %q has no numeric port", target)
	}
	host = strings.ToLower(host)
	// One trailing dot is the fully-qualified spelling of the same name, so it
	// is trimmed rather than treated as a distinction.
	host = strings.TrimSuffix(host, ".")
	// What remains must have no empty label. `a..b`, `.a.b` and the `a..` that
	// a second trailing dot leaves behind are all malformed names rather than
	// politer spellings of a real one, and a malformed name should be refused
	// where somebody can read the refusal — not silently kept as a target
	// that can never match.
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("egress target %q has an empty label in its host", target)
	}
	return net.JoinHostPort(host, port), nil
}

// numericPort reports whether port is a bare decimal port number in range.
// A named port ("https") is refused: it would mean two spellings of one port,
// and targets are compared as strings.
func numericPort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	n := 0
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n > 0 && n <= 65535
}

// hostChars reports whether host is written in what a name or an address is
// written in, and is an address if it has a colon in it.
func hostChars(host string) bool {
	if strings.TrimLeft(strings.ToLower(host), "abcdefghijklmnopqrstuvwxyz0123456789-._:") != "" {
		return false
	}
	return !strings.Contains(host, ":") || net.ParseIP(host) != nil
}
