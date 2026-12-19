// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNormalizeHost(t *testing.T) {
	for in, want := range map[string]string{
		"pypi.org":                  "pypi.org:443",
		" PyPI.org. ":               "pypi.org:443",
		"https://pypi.org/":         "pypi.org:443",
		"registry.example.org:8443": "registry.example.org:8443",
		"[2001:db8::1]:443":         "[2001:db8::1]:443",
	} {
		if got, err := NormalizeHost(in); err != nil || got != want {
			t.Errorf("NormalizeHost(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "  ", "*.pypi.org", "pypi.org/simple", "http://pypi.org", "https://pypi.org/simple/x",
		"pypi.org evil.example", "user@pypi.org", "pypi.org:https", "pypi.org:0", "pypi.org:70000",
		"a..b", ".pypi.org", "pypi.org,evil.example", strings.Repeat("a", 300) + ".example",
	} {
		if got, err := NormalizeHost(in); err == nil {
			t.Errorf("NormalizeHost(%q) = %q, want it refused", in, got)
		}
	}
	if ShowHost("pypi.org:443") != "pypi.org" || ShowHost("pypi.org:8443") != "pypi.org:8443" {
		t.Error("ShowHost drops the wrong port, or keeps the usual one")
	}
}

func conversation(t *testing.T, s *Store) string {
	t.Helper()
	p, err := s.CreatePersona("Wren"+fmt.Sprint(len(t.Name())), "")
	if err != nil {
		ps, _ := s.Personas()
		if len(ps) == 0 {
			t.Fatal(err)
		}
		p = ps[0]
	}
	c, err := s.NewConversation(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func TestHostsAreAskedGrantedAndRemembered(t *testing.T) {
	s := open(t)
	c, other := conversation(t, s), conversation(t, s)

	// Asking grants nothing.
	filed, err := s.AskHosts(c, []string{"pypi.org:443", "files.pythonhosted.org:443"}, false)
	if err != nil || len(filed) != 2 {
		t.Fatalf("AskHosts = %v, %v", filed, err)
	}
	if got, _ := s.ConversationHosts(c); len(got) != 0 {
		t.Fatalf("asking granted %v", got)
	}
	// Asking again files nothing twice, and a host the container tried is
	// filed beside what the persona asked for.
	filed, _ = s.AskHosts(c, []string{"pypi.org:443", "github.com:443"}, true)
	if len(filed) != 1 || filed[0] != "github.com:443" {
		t.Errorf("asked again: %v", filed)
	}
	asks, _ := s.HostAsks(c)
	if len(asks) != 3 || asks[0].Host != "pypi.org:443" || asks[0].Tried || !asks[2].Tried || asks[0].Known {
		t.Fatalf("waiting: %+v", asks)
	}
	if asks, _ := s.HostAsks(other); len(asks) != 0 {
		t.Errorf("another conversation has %+v waiting", asks)
	}

	// Granting some clears those from what waits and leaves the rest.
	now, err := s.GrantHosts(c, []string{"pypi.org:443", "files.pythonhosted.org:443"})
	if err != nil || strings.Join(now, " ") != "files.pythonhosted.org:443 pypi.org:443" {
		t.Fatalf("GrantHosts = %v, %v", now, err)
	}
	if asks, _ := s.HostAsks(c); len(asks) != 1 || asks[0].Host != "github.com:443" {
		t.Errorf("after the grant, waiting: %+v", asks)
	}
	if err := s.DropHostAsks(c, []string{"github.com:443"}); err != nil {
		t.Fatal(err)
	}
	if asks, _ := s.HostAsks(c); len(asks) != 0 {
		t.Errorf("after declining, waiting: %+v", asks)
	}
	// What is granted is not asked for again.
	if filed, _ := s.AskHosts(c, []string{"pypi.org:443"}, true); len(filed) != 0 {
		t.Errorf("a granted host was filed as waiting: %v", filed)
	}

	// The next conversation starts with nothing, and is told the host was
	// granted before.
	if got, _ := s.ConversationHosts(other); len(got) != 0 {
		t.Fatalf("a new conversation starts with %v", got)
	}
	s.AskHosts(other, []string{"pypi.org:443", "evil.example:443"}, true)
	asks, _ = s.HostAsks(other)
	if len(asks) != 2 || !asks[0].Known || asks[1].Known {
		t.Errorf("in the next conversation: %+v", asks)
	}
	if known, _ := s.KnownHosts(); strings.Join(known, " ") != "files.pythonhosted.org:443 pypi.org:443" {
		t.Errorf("remembered: %v", known)
	}

	// Taking one back leaves it remembered; forgetting leaves it granted
	// where it was.
	if now, _ := s.WithdrawHost(c, "pypi.org:443"); strings.Join(now, " ") != "files.pythonhosted.org:443" {
		t.Errorf("after taking one back: %v", now)
	}
	if err := s.ForgetHost("files.pythonhosted.org:443"); err != nil {
		t.Fatal(err)
	}
	if known, _ := s.KnownHosts(); strings.Join(known, " ") != "pypi.org:443" {
		t.Errorf("remembered after forgetting one: %v", known)
	}
	if now, _ := s.ConversationHosts(c); len(now) != 1 {
		t.Errorf("forgetting a host took it from a conversation: %v", now)
	}

	// An ended conversation is asked and granted nothing, and deleting it
	// leaves nothing of its hosts.
	if err := s.EndConversation(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GrantHosts(c, []string{"x.example:443"}); !errors.Is(err, ErrEnded) {
		t.Errorf("a grant to an ended conversation: %v", err)
	}
	if _, err := s.AskHosts(c, []string{"x.example:443"}, true); !errors.Is(err, ErrEnded) {
		t.Errorf("an ask in an ended conversation: %v", err)
	}
	if err := s.DeleteConversation(other); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM host_asks WHERE conversation = ?1) + (SELECT COUNT(*) FROM conversation_hosts WHERE conversation = ?1)`, other).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows of a deleted conversation's hosts are left", n)
	}
}

func TestHostsAreBounded(t *testing.T) {
	s := open(t)
	c := conversation(t, s)
	var many []string
	for i := range MaxHostAsks + 10 {
		many = append(many, fmt.Sprintf("h%d.example:443", i))
	}
	filed, err := s.AskHosts(c, many, true)
	if err != nil || len(filed) != MaxHostAsks {
		t.Fatalf("filed %d, %v, want %d", len(filed), err, MaxHostAsks)
	}
	var lots []string
	for i := range MaxHosts + 1 {
		lots = append(lots, fmt.Sprintf("g%d.example:443", i))
	}
	if _, err := s.GrantHosts(c, lots); !errors.Is(err, ErrTooManyHosts) {
		t.Fatalf("granting past the limit: %v", err)
	}
	if got, _ := s.ConversationHosts(c); len(got) != 0 {
		t.Errorf("a refused grant left %d hosts", len(got))
	}
}

func TestAPortIsItsNumberHoweverItIsWritten(t *testing.T) {
	if got, err := NormalizeHost("example.org:0443"); err != nil || got != "example.org:443" {
		t.Errorf("got %q, %v", got, err)
	}
}
