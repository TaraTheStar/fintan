// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"
)

// signins issues the challenges people sign in with and holds none of them.
//
// Anyone who can reach the box can ask for one. Whatever it kept for each
// would be a stranger's to fill: without a limit that is memory, and with
// one it is everybody's sign-in, pushed out before they have found their
// key. So a challenge is made from its own name with a key only this
// process has, and is made again from the name when it comes back. What is
// kept is the name of each one that signed somebody in, so that it does so
// once, and only a passkey that is registered here can add to those.
type signins struct {
	now func() time.Time
	key []byte

	mu    sync.Mutex
	spent map[string]time.Time // until when it would have worked
}

func newSignins(now func() time.Time) *signins {
	return &signins{now: now, key: randomBytes(32), spent: map[string]time.Time{}}
}

// A name is sixteen random bytes and the second it stops working.
const signinName = 16 + 8

func (s *signins) begin() (id string, challenge []byte) {
	name := binary.BigEndian.AppendUint64(randomBytes(16), uint64(s.now().Add(challengeTTL).Unix()))
	return b64(name), s.make(name)
}

func (s *signins) make(name []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte("fintan: a challenge to sign in\x00"))
	m.Write(name)
	return m.Sum(nil)
}

func (s *signins) read(id string) (name []byte, until time.Time, ok bool) {
	name, err := unb64(id)
	if err != nil || len(name) != signinName {
		return nil, time.Time{}, false
	}
	until = time.Unix(int64(binary.BigEndian.Uint64(name[16:])), 0)
	// One further off than any was made is not one that was made here.
	if now := s.now(); !now.Before(until) || until.After(now.Add(challengeTTL)) {
		return nil, time.Time{}, false
	}
	return name, until, true
}

// challenge is the challenge issued under id, if it could still work. It
// is the right one only if this process issued it: for an id somebody made
// up it is a value they cannot know, and so cannot have signed.
func (s *signins) challenge(id string) ([]byte, bool) {
	name, _, ok := s.read(id)
	if !ok {
		return nil, false
	}
	return s.make(name), true
}

// spend marks a challenge used by an answer that has been verified, and
// reports false if one already was.
func (s *signins) spend(id string) bool {
	name, until, ok := s.read(id)
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, t := range s.spent {
		if !now.Before(t) {
			delete(s.spent, k)
		}
	}
	// By its bytes: one name can be written more than one way.
	if _, used := s.spent[string(name)]; used {
		return false
	}
	s.spent[string(name)] = until
	return true
}
