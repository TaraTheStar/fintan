// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/base64"
	"net/http"
	"slices"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/push"
)

// Push to a phone (design §8.8). A device turns it on for itself, with the
// session alone: it grants nothing to a persona, and what it sends is a
// pointer to the device that asked.

type pushJSON struct {
	// Key is the box's public key, which the browser subscribes under.
	Key string `json:"key"`
	// Kinds are the kinds of notice that may be chosen, in order.
	Kinds []string `json:"kinds"`
	// On says this device has a subscription; Chosen is what it chose and
	// Gone that its push service said the subscription no longer exists.
	On     bool     `json:"on"`
	Chosen []string `json:"chosen"`
	Gone   bool     `json:"gone"`
}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request, a *authn) {
	key, err := s.d.PushKey()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := pushJSON{Key: key, Kinds: daemon.PushKinds, Chosen: []string{}}
	sub, ok, err := s.d.Box.PushSubscriptionOf(a.device.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if ok {
		out.On, out.Chosen, out.Gone = true, sub.Kinds, sub.Gone
	}
	writeJSON(w, http.StatusOK, out)
}

// pushKinds checks that every kind is one a device may choose, and puts
// them in the page's order with none twice.
func pushKinds(kinds []string) ([]string, error) {
	out := []string{}
	for _, k := range daemon.PushKinds {
		if slices.Contains(kinds, k) {
			out = append(out, k)
		}
	}
	for _, k := range kinds {
		if !slices.Contains(daemon.PushKinds, k) {
			return nil, bad("that is not a kind of notice")
		}
	}
	return out, nil
}

// handlePushSubscribe keeps the subscription this device's browser handed
// over, replacing any before it.
func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Endpoint string   `json:"endpoint"`
		P256DH   string   `json:"p256dh"`
		Auth     string   `json:"auth"`
		Kinds    []string `json:"kinds"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := push.ValidEndpoint(in.Endpoint); err != nil {
		s.fail(w, r, bad("this browser's push address is not one the box can send to"))
		return
	}
	p256dh, err1 := base64.RawURLEncoding.DecodeString(in.P256DH)
	auth, err2 := base64.RawURLEncoding.DecodeString(in.Auth)
	if err1 != nil || err2 != nil || push.ValidateKeys(p256dh, auth) != nil {
		s.fail(w, r, bad("this browser's push keys could not be read"))
		return
	}
	kinds, err := pushKinds(in.Kinds)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.d.Box.SetPushSubscription(a.person.ID, box.PushSubscription{
		Device: a.device.ID, Endpoint: in.Endpoint, P256DH: p256dh, Auth: auth, Kinds: kinds,
	}); err != nil {
		s.fail(w, r, err)
		return
	}
	s.handlePush(w, r, a)
}

func (s *Server) handlePushKinds(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Kinds []string `json:"kinds"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	kinds, err := pushKinds(in.Kinds)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.d.Box.SetPushKinds(a.person.ID, a.device.ID, kinds); err != nil {
		s.fail(w, r, err)
		return
	}
	s.handlePush(w, r, a)
}

func (s *Server) handlePushOff(w http.ResponseWriter, r *http.Request, a *authn) {
	if err := s.d.Box.RemovePushSubscription(a.person.ID, a.device.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.handlePush(w, r, a)
}
