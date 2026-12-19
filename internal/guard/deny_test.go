// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func withInterfaces(t *testing.T, cidrs ...string) {
	t.Helper()
	link.Lock()
	link.at = time.Time{}
	link.read = func() ([]net.Addr, error) {
		var out []net.Addr
		for _, c := range cidrs {
			ip, n, err := net.ParseCIDR(c)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, &net.IPNet{IP: ip, Mask: n.Mask})
		}
		return out, nil
	}
	link.Unlock()
	t.Cleanup(func() {
		link.Lock()
		link.read, link.at, link.prefixes = nil, time.Time{}, nil
		link.Unlock()
	})
}

func TestDeniedCoversWhatASharedListCannotName(t *testing.T) {
	withInterfaces(t, "2a01:db9:1:2::10/64", "192.168.1.5/24", "203.0.114.7/28")
	for ip, want := range map[string]bool{
		// The box's own link, under a global prefix.
		"2a01:db9:1:2::10":   true,
		"2a01:db9:1:2::beef": true,
		"203.0.114.1":        true,
		// A neighbouring prefix is somebody else's.
		"2a01:db9:1:3::1": false,
		"203.0.114.200":   false,
		// A private IPv4 address written as an IPv6 one.
		"64:ff9b::c0a8:101":  true,
		"64:ff9b::7f00:1":    true,
		"2002:c0a8:101::1":   true,
		"::ffff:192.168.1.1": true,
		"::192.168.1.1":      true,
		"::ffff:0:127.0.0.1": true,
		// Reserved, and never somewhere a page lives.
		"fec0::1":     true,
		"198.18.0.1":  true,
		"240.0.0.1":   true,
		"192.0.0.8":   true,
		"192.88.99.1": true,
		"100::1":      true,
		// The public internet still answers.
		"93.184.215.14":        false,
		"2606:2800:21f:cb07::": false,
	} {
		if got := denied(net.ParseIP(ip)); got != want {
			t.Errorf("denied(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestOnLinkKeepsTheLastListWhenInterfacesCannotBeRead(t *testing.T) {
	withInterfaces(t, "2a01:db9:1:2::10/64")
	if !denied(net.ParseIP("2a01:db9:1:2::1")) {
		t.Fatal("the local prefix was not denied")
	}
	link.Lock()
	link.at = time.Time{}
	link.read = func() ([]net.Addr, error) { return nil, net.ErrClosed }
	link.Unlock()
	if !denied(net.ParseIP("2a01:db9:1:2::1")) {
		t.Fatal("a failed read opened the local prefix")
	}
}

// An address DHCPv6 gave out names only itself. Its neighbours are on the
// same /64, and no farther.
func TestALoneAddressStillKnowsItsNeighbours(t *testing.T) {
	withInterfaces(t, "2a01:db9:1:2::10/128", "::1/128", "203.0.114.7/32")
	for ip, want := range map[string]bool{
		"2a01:db9:1:2::beef": true,
		"2a01:db9:1:3::1":    false,
		"203.0.114.8":        false,
	} {
		if got := denied(net.ParseIP(ip)); got != want {
			t.Errorf("denied(%s) = %v, want %v", ip, got, want)
		}
	}
}

// On a network that reaches IPv4 only through NAT64, an IPv4-only host is
// answered with an IPv6 address that carries its IPv4 one. That address is
// judged as the IPv4 one it carries: public is reached, private is not.
func TestANAT64AddressIsJudgedByTheIPv4AddressItCarries(t *testing.T) {
	withInterfaces(t, "2a01:db9:1:2::10/64", "192.168.1.5/24", "203.0.114.7/28")
	for ip, want := range map[string]bool{
		"64:ff9b::5db8:d70e": false, // 93.184.215.14
		"64:ff9b::808:808":   false, // 8.8.8.8
		"64:ff9b::c0a8:101":  true,  // 192.168.1.1
		"64:ff9b::a00:1":     true,  // 10.0.0.1
		"64:ff9b::7f00:1":    true,  // 127.0.0.1
		"64:ff9b::cb00:7201": true,  // 203.0.114.1, on this machine's link
		"64:ff9b::c633:6401": true,  // 198.51.100.1, documentation
		"64:ff9b::6440:1":    true,  // 100.64.0.1, shared address space
		// The locally assigned prefix places the address by its own length.
		"64:ff9b:1::5db8:d70e": true,
	} {
		if got := denied(net.ParseIP(ip)); got != want {
			t.Errorf("denied(%s) = %v, want %v", ip, got, want)
		}
	}
}

// To a container, a name that resolves to the address the box's own name
// does is the home's router, and refused; until the box has a name, nothing
// is known of it. A fetch still reaches it.
func TestTheHomesOwnAddressIsRefusedToAContainer(t *testing.T) {
	withInterfaces(t, "192.168.1.5/24")
	public := net.ParseIP("81.2.69.160")
	if containerDenied(public) {
		t.Fatal("a public address was refused before the box had a name")
	}
	asked := 0
	answer := []netip.Addr{netip.MustParseAddr("81.2.69.160")}
	var fail error
	home.Lock()
	home.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
		asked++
		if name != "box.example.org" {
			t.Errorf("looked up %q", name)
		}
		return slices.Clone(answer), fail
	}
	home.Unlock()
	t.Cleanup(func() {
		home.Lock()
		home.lookup, home.name, home.at, home.addrs = nil, "", time.Time{}, nil
		home.Unlock()
	})
	Home("box.example.org")
	if !containerDenied(public) || !containerDenied(net.ParseIP("64:ff9b::5102:45a0")) {
		t.Fatal("the box's own address was not refused")
	}
	if denied(public) {
		t.Error("a fetch was refused the home's address, where a calendar may be kept")
	}
	if containerDenied(net.ParseIP("81.2.69.161")) {
		t.Error("an address beside it was refused")
	}
	if asked != 1 {
		t.Errorf("looked up %d times within a minute", asked)
	}
	// Moved: the old address is somebody else's once the name has followed.
	// A lookup that fails keeps what was known.
	home.Lock()
	home.at = time.Time{}
	home.Unlock()
	fail = net.ErrClosed
	if !containerDenied(public) {
		t.Fatal("a failed lookup forgot the home's address")
	}
	fail, answer = nil, []netip.Addr{netip.MustParseAddr("81.2.69.170")}
	home.Lock()
	home.at = time.Time{}
	home.Unlock()
	if containerDenied(public) || !containerDenied(net.ParseIP("81.2.69.170")) {
		t.Error("the home's new address was not the one refused")
	}
}
