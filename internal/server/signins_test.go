// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"testing"
	"time"
)

// A challenge to sign in is made again from its name, for as long as it
// lasts and by the process that made it, and signs somebody in once.
func TestASigninChallengeIsHeldNowhereAndUsedOnce(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	s := newSignins(clock)
	id, made := s.begin()
	other, _ := s.begin()
	if len(s.spent) != 0 {
		t.Fatal("beginning left something held")
	}
	if got, ok := s.challenge(id); !ok || !bytes.Equal(got, made) {
		t.Fatal("a challenge was not made again from its name")
	}
	if got, _ := s.challenge(other); bytes.Equal(got, made) {
		t.Fatal("two names make one challenge")
	}
	if got, _ := newSignins(clock).challenge(id); bytes.Equal(got, made) {
		t.Fatal("another process makes the same challenge")
	}
	if !s.spend(id) {
		t.Fatal("it did not work once")
	}
	// The same name written another way is the same name.
	for _, again := range []string{id, id + "=", id + "=="} {
		if s.spend(again) {
			t.Fatalf("%q worked twice", again)
		}
	}
	for _, bad := range []string{"", "x", b64(make([]byte, signinName)), b64(bytes.Repeat([]byte{0x7f}, signinName)), b64(bytes.Repeat([]byte{0xff}, signinName))} {
		if _, ok := s.challenge(bad); ok {
			t.Errorf("%q was taken for a challenge", bad)
		}
	}
	now = now.Add(challengeTTL + time.Second)
	if _, ok := s.challenge(other); ok || s.spend(other) {
		t.Fatal("it worked after its time")
	}
	fresh, _ := s.begin()
	if !s.spend(fresh) || len(s.spent) != 1 {
		t.Fatalf("%d held, and one could still be used again", len(s.spent))
	}
}
