// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// The home's own public IPv4 address is on its router, not on this machine,
// so nothing above names it. A name that resolves to it is dialled out to
// the router and turned back in, to whatever the router forwards and, on
// many, to its own settings page, which it shows to anything that arrives
// from inside. A box with a name of its own is reached at that address, so
// the addresses its name resolves to are refused as the home's to what a
// container reaches: there code can try the settings page's password for as
// long as it likes. A persona's fetch and an outside calendar still reach
// it, since a calendar kept at home under a public name is fetched that way,
// and neither can do more than read a page. A box with no public name does
// not know its home's address, and this does not cover it.

// homeTTL is how long the name's addresses are trusted. A home's address
// changes, and whatever keeps the name pointed at it follows within minutes.
const homeTTL = time.Minute

var home struct {
	sync.Mutex
	name  string
	at    time.Time
	addrs []netip.Addr
	// lookup resolves the name, replaced in tests.
	lookup func(ctx context.Context, name string) ([]netip.Addr, error)
}

// Home tells the guard the name the box is reached by from outside. An empty
// name, as for a box that serves only its own machine, says nothing.
func Home(name string) {
	home.Lock()
	defer home.Unlock()
	if name != home.name {
		home.name, home.at, home.addrs = name, time.Time{}, nil
	}
}

// homeAddrs returns the addresses the box's own name resolves to. If it
// cannot be resolved the last good list is kept, as for this machine's
// own networks.
func homeAddrs() []netip.Addr {
	home.Lock()
	defer home.Unlock()
	if home.name == "" || !home.at.IsZero() && time.Since(home.at) < homeTTL {
		return home.addrs
	}
	lookup := home.lookup
	if lookup == nil {
		lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addrs, err := lookup(ctx, home.name)
	// Tried again at the next dial, not a minute later.
	if err != nil {
		return home.addrs
	}
	for i, a := range addrs {
		addrs[i] = a.Unmap()
	}
	home.addrs, home.at = addrs, time.Now()
	return addrs
}

// atHome reports whether addr is one the box's own name resolves to.
func atHome(addr netip.Addr) bool { return slices.Contains(homeAddrs(), addr) }
