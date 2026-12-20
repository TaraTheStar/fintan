// SPDX-License-Identifier: AGPL-3.0-or-later

package box

import (
	"bytes"
	"errors"
	"testing"
)

// The key is made once and kept: a browser's subscription is bound to it.
func TestPushKeyIsMadeOnce(t *testing.T) {
	s := open(t)
	made := 0
	mint := func() ([]byte, error) { made++; return []byte{byte(made)}, nil }
	a, err := s.PushKey(mint)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.PushKey(mint)
	if err != nil {
		t.Fatal(err)
	}
	if made != 1 || !bytes.Equal(a, b) {
		t.Fatalf("made %d keys, read %v then %v", made, a, b)
	}
	if _, err := s.PushKey(func() ([]byte, error) { return nil, errors.New("no") }); err != nil {
		t.Fatalf("a kept key was made again: %v", err)
	}
}

func TestADeviceHasOneSubscription(t *testing.T) {
	s := open(t)
	d, p := arrive(t, s, LinkSetup, "", "Ada")
	sub := PushSubscription{Device: d.ID, Endpoint: "https://push.example/1", P256DH: []byte("k1"), Auth: []byte("a1"), Kinds: []string{"reminder", "event"}}
	if err := s.SetPushSubscription(p.ID, sub); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.PushSubscriptionOf(d.ID)
	if err != nil || !ok {
		t.Fatalf("PushSubscriptionOf = %v, %v", ok, err)
	}
	if got.Endpoint != sub.Endpoint || !got.Wants("event") || got.Wants("task") || got.Gone {
		t.Fatalf("kept %+v", got)
	}
	// Subscribing again replaces it, and clears a mark of gone.
	if err := s.MarkPushGone(d.ID, sub.Endpoint); err != nil {
		t.Fatal(err)
	}
	sub.Endpoint, sub.Kinds = "https://push.example/2", []string{"task"}
	if err := s.SetPushSubscription(p.ID, sub); err != nil {
		t.Fatal(err)
	}
	all, err := s.PushSubscriptions(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[d.ID].Endpoint != "https://push.example/2" || all[d.ID].Gone || !all[d.ID].Wants("task") {
		t.Fatalf("after subscribing again: %+v", all)
	}
}

// Marking gone names the endpoint sent to, so a subscription made while a
// message was on its way to the old one is not marked.
func TestMarkPushGoneOnlyMarksTheEndpointSentTo(t *testing.T) {
	s := open(t)
	d, p := arrive(t, s, LinkSetup, "", "Ada")
	if err := s.SetPushSubscription(p.ID, PushSubscription{Device: d.ID, Endpoint: "https://push.example/new", P256DH: []byte("k"), Auth: []byte("a"), Kinds: []string{"reminder"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPushGone(d.ID, "https://push.example/old"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.PushSubscriptionOf(d.ID); got.Gone {
		t.Fatal("a newer subscription was marked gone for an older one's answer")
	}
	if err := s.MarkPushGone(d.ID, "https://push.example/new"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.PushSubscriptionOf(d.ID); !got.Gone {
		t.Fatal("the endpoint sent to was not marked gone")
	}
}

func TestPushSubscriptionsAreTheirPersonsOwn(t *testing.T) {
	s := open(t)
	ada, adaP := arrive(t, s, LinkSetup, "", "Ada")
	_, graceP := arrive(t, s, LinkInvite, "", "Grace")
	sub := PushSubscription{Device: ada.ID, Endpoint: "https://push.example/1", P256DH: []byte("k"), Auth: []byte("a"), Kinds: []string{"reminder"}}
	if err := s.SetPushSubscription(graceP.ID, sub); !errors.Is(err, ErrNotFound) {
		t.Fatalf("subscribing another person's device: %v, want ErrNotFound", err)
	}
	if err := s.SetPushSubscription(adaP.ID, sub); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPushKinds(graceP.ID, ada.ID, []string{"task"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changing another person's kinds: %v, want ErrNotFound", err)
	}
	if err := s.RemovePushSubscription(graceP.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.PushSubscriptionOf(ada.ID); !ok {
		t.Fatal("another person removed the subscription")
	}
	if all, _ := s.PushSubscriptions(graceP.ID); len(all) != 0 {
		t.Fatalf("Grace is listed Ada's subscription: %+v", all)
	}
	if err := s.SetPushKinds(adaP.ID, ada.ID, []string{}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.PushSubscriptionOf(ada.ID); len(got.Kinds) != 0 {
		t.Fatalf("kinds after choosing none: %v", got.Kinds)
	}
	if err := s.RemovePushSubscription(adaP.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.PushSubscriptionOf(ada.ID); ok {
		t.Fatal("the subscription outlived turning it off")
	}
	if err := s.SetPushKinds(adaP.ID, ada.ID, []string{"task"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("kinds with no subscription: %v, want ErrNotFound", err)
	}
}

// Removing a device takes its subscription with it.
func TestRemovingADeviceDropsItsSubscription(t *testing.T) {
	s := open(t)
	first, p := arrive(t, s, LinkSetup, "", "Ada")
	second, _ := arrive(t, s, LinkDevice, p.ID, "Ada")
	if err := s.SetPushSubscription(p.ID, PushSubscription{Device: second.ID, Endpoint: "https://push.example/1", P256DH: []byte("k"), Auth: []byte("a"), Kinds: []string{"reminder"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDevice(p.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.PushSubscriptions(p.ID); len(all) != 0 {
		t.Fatalf("a removed device's subscription is still listed: %+v", all)
	}
	_ = first
}
