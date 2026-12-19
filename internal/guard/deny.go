// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/TaraTheStar/azoth/netsec"
)

// reserved lists ranges the shared classification lets through and a box in
// a home must not dial. Each is either never a public destination or a way
// of writing a private IPv4 address as an IPv6 one, which would otherwise
// walk past a check that only knows the IPv4 spelling.
var reserved = mustPrefixes(
	"192.0.0.0/24",    // protocol assignments
	"192.0.2.0/24",    // documentation
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"240.0.0.0/4",     // reserved
	"192.88.99.0/24",  // 6to4 relays, withdrawn
	"::/96",           // IPv4-compatible: the last 32 bits are an IPv4 address
	"::ffff:0:0:0/96", // IPv4-translated: likewise
	"100::/64",        // discard only
	"64:ff9b:1::/48",  // NAT64, locally assigned
	"2002::/16",       // 6to4: bits 16-48 are an IPv4 address
	"2001::/32",       // Teredo
	"2001:db8::/32",   // documentation
	"fec0::/10",       // site-local, deprecated and still routed by some stacks
)

// nat64 is the well-known prefix of NAT64. The locally assigned one,
// 64:ff9b:1::/48, places the IPv4 address by a length only its network
// knows, and stays refused above.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

// denied is the guard's address check: the shared classification, the
// reserved ranges above, and every network this machine is directly on.
//
// The last is what covers IPv6 at home. There a laptop, a printer and the
// box itself all hold global addresses, which no list of private ranges
// names; what makes them private is that they share a link with the box.
func denied(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	// On a network that reaches IPv4 only through NAT64, its resolver
	// answers for an IPv4-only host with this prefix and the IPv4 address
	// after it. Refused outright, every such host would be, as being at
	// home; so it is judged as the IPv4 address it carries, which is where
	// the translation goes.
	if nat64.Contains(addr) {
		v4 := addr.As16()
		return denied(net.IPv4(v4[12], v4[13], v4[14], v4[15]))
	}
	if netsec.IsDeniedIP(ip) {
		return true
	}
	addr = addr.Unmap()
	for _, p := range reserved {
		if p.Contains(addr) {
			return true
		}
	}
	for _, p := range onLink() {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// containerDenied is denied with the home's own public address as well
// (home.go), for what a container reaches.
func containerDenied(ip net.IP) bool {
	if denied(ip) {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if nat64.Contains(addr) {
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte(b[12:16]))
	}
	return atHome(addr)
}

// onLinkTTL is how long the interface list is trusted. Addresses change when
// a lease renews or a prefix is renumbered, so it is read again, but not on
// every dial.
const onLinkTTL = time.Minute

var link struct {
	sync.Mutex
	at       time.Time
	prefixes []netip.Prefix
	// read is the source of interface addresses, replaced in tests.
	read func() ([]net.Addr, error)
}

// onLink returns the prefixes of this machine's own interfaces. If they
// cannot be read the last good list is kept: a guard that forgot the local
// network because of one failed read would be open exactly when something
// was wrong.
func onLink() []netip.Prefix {
	link.Lock()
	defer link.Unlock()
	if !link.at.IsZero() && time.Since(link.at) < onLinkTTL {
		return link.prefixes
	}
	read := link.read
	if read == nil {
		read = net.InterfaceAddrs
	}
	addrs, err := read()
	if err != nil {
		return link.prefixes
	}
	var out []netip.Prefix
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		ones, _ := n.Mask.Size()
		ip = ip.Unmap()
		if ones > ip.BitLen() {
			ones = ip.BitLen()
		}
		// An address given out by DHCPv6 comes with no word of who else is on
		// the link, which is the /64 it is in.
		if ip.Is6() && !ip.IsLoopback() && ones > 64 {
			ones = 64
		}
		out = append(out, netip.PrefixFrom(ip, ones).Masked())
	}
	link.prefixes, link.at = out, time.Now()
	return out
}
