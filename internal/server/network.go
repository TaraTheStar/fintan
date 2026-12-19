// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/TaraTheStar/fintan/internal/person"
)

// What a conversation's container may reach is its person's to decide, host
// by host, and nobody else's: the operator neither approves a host nor is
// shown one. Granting widens what code in the container can send out, so it
// takes a touch whose sentence names every host. Declining what was asked
// for and taking a host back only narrow, and need a session.

type networkParams struct {
	Conversation string   `json:"conversation"`
	Hosts        []string `json:"hosts"`
}

// networkGrant checks who is asking and reads the hosts as the broker will
// compare them.
func (s *Server) networkGrant(a *authn, raw json.RawMessage) (person.Conversation, []string, error) {
	var p networkParams
	if err := decodeParams(raw, &p); err != nil {
		return person.Conversation{}, nil, err
	}
	c, err := a.conversation(p.Conversation)
	if err != nil {
		return c, nil, err
	}
	// A device limited to some personas uses what was granted and cannot
	// add to it.
	if a.device.Narrowed {
		return c, nil, errNarrowed
	}
	switch {
	case c.Ended():
		return c, nil, conflict("this conversation is finished, and its container is gone")
	case c.Disposable || !a.home.Containers():
		return c, nil, bad("this conversation has no container")
	case len(p.Hosts) == 0:
		return c, nil, bad("no host was named")
	case len(p.Hosts) > person.MaxHostAsks:
		return c, nil, bad("that is more hosts than one approval can show")
	}
	hosts := make([]string, 0, len(p.Hosts))
	for _, raw := range p.Hosts {
		h, err := person.NormalizeHost(raw)
		if err != nil {
			return c, nil, bad(err.Error())
		}
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return c, hosts, nil
}

func networkGrantSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	c, hosts, err := s.networkGrant(a, raw)
	if err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(c.Persona)
	if err != nil {
		return shown{}, err
	}
	known, err := a.home.Store.KnownHosts()
	if err != nil {
		return shown{}, err
	}
	// Every host is named, and which of them this person has never
	// granted: a familiar list with one new name in it is where a host
	// somebody planted would hide.
	var all, fresh []string
	for _, h := range hosts {
		all = append(all, person.ShowHost(h))
		if !slices.Contains(known, h) {
			fresh = append(fresh, person.ShowHost(h))
		}
	}
	before := "You have approved all of them before."
	switch {
	case len(fresh) == len(hosts) && len(hosts) == 1:
		before = "You have not approved it before."
	case len(fresh) == len(hosts):
		before = "You have not approved any of them before."
	case len(fresh) > 0:
		before = "New to you: " + strings.Join(fresh, ", ") + "."
	case len(hosts) == 1:
		before = "You have approved it before."
	}
	title := c.Title
	if title == "" {
		title = "untitled"
	}
	return say("Let the container in the conversation %q with %q reach: %s. %s Code running there can send anything in the container to these, until the conversation ends or you take them back.",
		title, persona.Name, strings.Join(all, ", "), before)
}

func networkGrantRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	c, hosts, err := s.networkGrant(a, raw)
	if err != nil {
		return nil, err
	}
	switch err := a.home.GrantHosts(c.ID, hosts); {
	case errors.Is(err, person.ErrTooManyHosts):
		return nil, conflict(err.Error())
	case errors.Is(err, person.ErrEnded):
		return nil, conflict("this conversation is finished, and its container is gone")
	case err != nil:
		return nil, err
	}
	return s.networkOut(a, c)
}

type hostJSON struct {
	// Host is the host and port, as it is granted and compared.
	Host string `json:"host"`
	// Name is the same for a person to read.
	Name string `json:"name"`
	// Tried says the container tried it and was refused; otherwise the
	// persona asked. Known says this person has approved it before.
	Tried bool `json:"tried,omitempty"`
	Known bool `json:"known,omitempty"`
}

func (s *Server) networkOut(a *authn, c person.Conversation) (map[string]any, error) {
	n, err := a.home.Network(c.ID)
	if err != nil {
		return nil, err
	}
	granted := make([]hostJSON, 0, len(n.Granted))
	for _, h := range n.Granted {
		granted = append(granted, hostJSON{Host: h, Name: person.ShowHost(h)})
	}
	asked := make([]hostJSON, 0, len(n.Asked))
	for _, h := range n.Asked {
		// Whether its person has approved the host before, in whatever
		// conversation, is said only to a device that could approve it
		// now. To one limited to some personas it would tell what the
		// others reach, a host at a time.
		asked = append(asked, hostJSON{Host: h.Host, Name: person.ShowHost(h.Host), Tried: h.Tried, Known: h.Known && !a.device.Narrowed})
	}
	// What the container was given is named to any device that can open
	// the conversation. What else its person has is named only to one that
	// could give it.
	secrets, err := a.home.Secrets(c.ID)
	if err != nil {
		return nil, err
	}
	given, others := secretsOut(secrets.Given), []usedSecretJSON{}
	if !a.device.Narrowed {
		others = secretsOut(secrets.Others)
	}
	return map[string]any{
		"granted": granted, "asked": asked, "canGrant": !a.device.Narrowed,
		"secrets": given, "otherSecrets": others,
		// Whether there is a container to give a network to at all.
		"container": !c.Ended() && !c.Disposable && a.home.Containers(),
	}, nil
}

// handleNetwork says what a conversation's container may reach and what is
// waiting for an answer.
func (s *Server) handleNetwork(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.networkOut(a, c)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleNetworkDecline drops hosts that were waiting. Nothing was granted.
func (s *Server) handleNetworkDecline(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Hosts []string `json:"hosts"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.DeclineHosts(c.ID, in.Hosts); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeNetwork(w, r, a, c)
}

// handleNetworkWithdraw takes a host back from a conversation's container,
// at once.
func (s *Server) handleNetworkWithdraw(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.WithdrawHost(c.ID, in.Host); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeNetwork(w, r, a, c)
}

func (s *Server) writeNetwork(w http.ResponseWriter, r *http.Request, a *authn, c person.Conversation) {
	out, err := s.networkOut(a, c)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleHosts lists the hosts a person has approved before, in any
// conversation of any persona, which is why a device limited to some
// personas is not shown them.
func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request, a *authn) {
	if a.device.Narrowed {
		s.fail(w, r, errNotFound)
		return
	}
	known, err := a.home.Store.KnownHosts()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]hostJSON, 0, len(known))
	for _, h := range known {
		out = append(out, hostJSON{Host: h, Name: person.ShowHost(h)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"hosts": out, "containers": a.home.Containers()})
}

// handleHostForget stops remembering a host. It opens nothing and closes
// nothing: a remembered host still takes a touch.
func (s *Server) handleHostForget(w http.ResponseWriter, r *http.Request, a *authn) {
	if a.device.Narrowed {
		s.fail(w, r, errNotFound)
		return
	}
	var in struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.Store.ForgetHost(in.Host); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
