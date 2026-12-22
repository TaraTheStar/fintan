// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/webauthn"
)

// ---- challenges ----

// The kinds of ceremony a challenge can be issued for. A challenge issued
// for one kind is never accepted for another, so a sign-in assertion cannot
// be replayed as an approval or the reverse.
const (
	pendJoin   = "join"
	pendTouch  = "touch"
	pendUnlock = "unlock"
	pendRenew  = "renew" // a passkey made in place of a device's own
)

// pending is one issued challenge and what it was issued for.
type pending struct {
	kind      string
	challenge []byte
	expires   time.Time

	// join
	token       string
	personID    string
	personName  string
	personaName string
	deviceName  string

	// touch: the device that asked, and the one action the challenge is
	// bound to. Finishing runs exactly this and nothing the request says.
	device string
	action string
	params []byte
	// shown is a digest of what the person read, for an action whose
	// sentence can stop being true of its id before the touch.
	shown [sha256.Size]byte
}

// challengeTTL is how long a person has to answer a passkey prompt.
const challengeTTL = 5 * time.Minute

// Budgets for outstanding challenges. Beginning a join takes a link that
// still works, and beginning an approval takes a session, so neither is a
// stranger's to fill. A full budget makes room by dropping its oldest.
// Signing in takes nothing at all, so its challenges are not held: see
// signins.
//
// Each budget is its holder's own: a link's or a device's. Somebody with
// one link, asking over and over, drops their own earlier challenges and
// nobody else's, so one invited person cannot keep another from joining.
const (
	maxJoinPerLink   = 8 // challenges one link may have open at once
	maxTouchPerOwner = 4 // approvals one device may have open at once
)

type pendingStore struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*pending
	// order lists ids oldest first, per budget: one for joining, and the
	// device's for a touch or an unlock.
	order map[string][]string
}

func newPendingStore(now func() time.Time) *pendingStore {
	return &pendingStore{now: now, m: map[string]*pending{}, order: map[string][]string{}}
}

func (p *pending) budget() (key string, limit int) {
	if p.kind == pendTouch || p.kind == pendUnlock || p.kind == pendRenew {
		return p.kind + ":" + p.device, maxTouchPerOwner
	}
	// By what the link hashes to, so the link itself is held in one place.
	link := sha256.Sum256([]byte(p.token))
	return p.kind + ":" + string(link[:]), maxJoinPerLink
}

// put stores a challenge and returns its id.
func (ps *pendingStore) put(p *pending) (string, error) {
	p.challenge = randomBytes(32)
	id := b64(randomBytes(18))
	key, limit := p.budget()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p.expires = ps.now().Add(challengeTTL)
	// Ids already taken or dropped are skipped over as the queue is trimmed.
	q := ps.order[key][:0:0]
	for _, old := range ps.order[key] {
		if _, live := ps.m[old]; live {
			q = append(q, old)
		}
	}
	for len(q) >= limit {
		delete(ps.m, q[0])
		q = q[1:]
	}
	ps.order[key] = append(q, id)
	ps.m[id] = p
	ps.sweep()
	return id, nil
}

// sweep drops what has run out, and the queues left empty by it, so that
// neither grows with every link and device there has ever been. The caller
// holds mu.
func (ps *pendingStore) sweep() {
	now := ps.now()
	for id, p := range ps.m {
		if now.After(p.expires) {
			delete(ps.m, id)
		}
	}
	for key, q := range ps.order {
		live := q[:0]
		for _, id := range q {
			if _, ok := ps.m[id]; ok {
				live = append(live, id)
			}
		}
		if len(live) == 0 {
			delete(ps.order, key)
		} else {
			ps.order[key] = live
		}
	}
}

// take removes and returns a challenge of the given kind. A challenge is
// used once: it is gone whether or not what follows succeeds, so a failed
// attempt cannot be retried against the same one.
func (ps *pendingStore) take(id, kind string) (*pending, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p, ok := ps.m[id]
	if !ok {
		return nil, false
	}
	delete(ps.m, id)
	key, _ := p.budget()
	if q := ps.order[key]; len(q) > 0 {
		kept := q[:0]
		for _, old := range q {
			if old != id {
				kept = append(kept, old)
			}
		}
		if len(kept) == 0 {
			delete(ps.order, key)
		} else {
			ps.order[key] = kept
		}
	}
	if p.kind != kind || !ps.now().Before(p.expires) {
		return nil, false
	}
	return p, true
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("server: no randomness: " + err.Error())
	}
	return b
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// unb64 decodes what a browser sent. Padding is tolerated because some
// encoders add it.
func unb64(s string) ([]byte, error) {
	for len(s) > 0 && s[len(s)-1] == '=' {
		s = s[:len(s)-1]
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func (s *Server) expected(challenge []byte) webauthn.Expected {
	// Every ceremony requires the authenticator to verify its user. A
	// passkey is the only thing a person signs in and approves with, so
	// "somebody touched the key" is not enough for any of them.
	return webauthn.Expected{Challenge: challenge, Origins: []string{s.origin}, RPID: s.rpID, RequireUserVerification: true}
}

// prfSalt is what every passkey is asked to make its secret from. It is
// one value for the whole box and never changes: the secret a passkey gives
// for it is what wraps its person's data key, so a different salt would be
// a different secret and open nothing.
var prfSalt = []byte("fintan: the secret that wraps a person's data key")

// prfExtension is the part of a ceremony that asks the passkey for its
// secret. It rides every ceremony, so each touch can also unlock.
func prfExtension() map[string]any {
	return map[string]any{"prf": map[string]any{"eval": map[string]string{"first": b64(prfSalt)}}}
}

// secretJSON is the secret a device gives with a ceremony: what its passkey
// answered, or what a key the device keeps answered in its place.
type secretJSON struct {
	Secret     string `json:"secret"`
	SecretFrom string `json:"secretFrom"`
	// DeviceSecret is what the device's own key gives, sent beside a
	// passkey's secret by a device that has both: one that kept a key of
	// its own until its passkey began giving a secret.
	DeviceSecret string `json:"deviceSecret"`
}

func readSecret(s string) []byte {
	if s == "" {
		return nil
	}
	b, err := unb64(s)
	if err != nil || len(b) != daemon.SecretSize {
		return nil
	}
	return b
}

// offer hands a device's secret to its person's Home once the ceremony it
// came with has been verified, and reports whether the device is still
// locked and why. A secret of the wrong shape is treated as none.
//
// Nothing here logs the request it was read from.
func (s *Server) offer(home *daemon.Home, device box.Device, in secretJSON) (string, error) {
	secret, from := in.read()
	defer clear(secret)
	lock, err := home.Offer(device, secret, from)
	if err != nil || lock == daemon.LockNone || from != box.WrapPasskey {
		return lock, err
	}
	// The passkey's secret opened nothing. If the device still has the key
	// it kept before its passkey gave one, that opens it, and the copy is
	// then made again under the passkey's secret. The browser throws its
	// own key away after this, so the copy it opened goes too.
	old := readSecret(in.DeviceSecret)
	defer clear(old)
	if old == nil {
		return lock, nil
	}
	if opened, err := home.Offer(device, old, box.WrapDevice); err != nil || opened != daemon.LockNone {
		return lock, err
	}
	lock, err = home.Offer(device, secret, from)
	if err != nil || lock != daemon.LockNone {
		return lock, err
	}
	return lock, home.ForgetKept(device, old)
}

// read returns the secret a ceremony carried and where it came from, or
// nothing for one of the wrong shape.
func (in secretJSON) read() ([]byte, string) {
	if in.SecretFrom != box.WrapPasskey && in.SecretFrom != box.WrapDevice {
		return nil, ""
	}
	return readSecret(in.Secret), in.SecretFrom
}

// writeLock answers a ceremony that signed a device in or tried to unlock
// it.
func writeLock(w http.ResponseWriter, lock string) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "locked": lock != daemon.LockNone, "lock": lock})
}

// notePRF records what a device's passkey answered when asked for a secret.
// It is the page's own account of its own passkey, and decides nothing but
// what the Devices page says.
func (s *Server) notePRF(device box.Device, reported string) {
	if !box.ValidPRF(reported) || reported == device.PRF {
		return
	}
	// A passkey that has given a secret is not set back by a ceremony that
	// only says it could, or by one that got none: the same passkey is
	// used from several browsers, and the answer is the browser's as much
	// as the passkey's.
	if device.PRF == box.PRFYes {
		return
	}
	if err := s.d.Box.SetDevicePRF(device.ID, reported); err != nil {
		s.log.Warn("could not record what a passkey answered", "device", device.ID, "err", err)
	}
}

var errExpired = userError{http.StatusGone, "that took too long; start again"}

// ---- state ----

type certJSON struct {
	NotAfter time.Time `json:"notAfter"`
	Expired  bool      `json:"expired"`
	// DaysLeft is whole days until expiry, negative once it has passed.
	DaysLeft int `json:"daysLeft"`
}

// handleState is what a page with no session may know: whether it is signed
// in, whether the box is still waiting for its first person, and whether the
// certificate has expired. It says nothing about who is on the box to
// anyone who is not on it.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"signedIn": false}
	if a, err := s.session(r); err == nil {
		out["signedIn"] = true
		// A device that is signed in is told its own person's name, and
		// whether a touch is needed before anything is shown.
		out["person"] = a.person.Name
		lock, err := a.home.LockState(a.device)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out["locked"], out["lock"] = lock != daemon.LockNone, lock
		// A device that came by a recover link is told so, since no touch
		// on it or unlock elsewhere will open it.
		out["recovering"] = a.device.Recovering
		if lock != daemon.LockNone {
			// Whether a recovery key exists to be typed.
			choice, _, err := a.home.Recovery()
			if err != nil {
				s.fail(w, r, err)
				return
			}
			out["recoveryKey"] = choice == box.RecoveryKey
		}
	}
	n, err := s.d.Box.CountPeople()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out["fresh"] = n == 0
	// A page that was loaded before the box was updated learns it here. It
	// says no more than the page itself, which anybody is served.
	if s.page != "" {
		out["page"] = s.page
	}
	if s.cert != nil {
		if notAfter, ok := s.cert(); ok {
			left := notAfter.Sub(s.now())
			out["certificate"] = certJSON{NotAfter: notAfter, Expired: left <= 0, DaysLeft: int(left.Hours() / 24)}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- arriving: setup, invitation, another device ----

// handleLink says what a one-time link is for, without spending it, so the
// page can explain itself before asking for a passkey.
func (s *Server) handleLink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	l, err := s.d.Box.Link(in.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"kind": l.Kind, "expiresAt": l.ExpiresAt}
	switch l.Kind {
	case box.LinkInvite:
		out["name"] = l.Note
	case box.LinkDevice, box.LinkRecover:
		if p, err := s.d.Box.Person(l.Person); err == nil {
			out["name"] = p.Name
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type credentialDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (s *Server) handleJoinBegin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token       string `json:"token"`
		PersonName  string `json:"personName"`
		PersonaName string `json:"personaName"`
		DeviceName  string `json:"deviceName"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	l, err := s.d.Box.Link(in.Token)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := &pending{kind: pendJoin, token: in.Token}
	if p.deviceName, err = box.CleanName("the device's name", in.DeviceName); err != nil {
		s.fail(w, r, bad(err.Error()))
		return
	}
	var exclude []credentialDescriptor
	if l.Kind == box.LinkDevice || l.Kind == box.LinkRecover {
		owner, err := s.d.Box.Person(l.Person)
		if err != nil {
			s.fail(w, r, box.ErrLinkSpent)
			return
		}
		p.personID, p.personName = owner.ID, owner.Name
		// The person's existing passkeys are named so the browser refuses to
		// make a second one on an authenticator that already holds one.
		devices, err := s.d.Box.Devices(owner.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, d := range devices {
			exclude = append(exclude, credentialDescriptor{Type: "public-key", ID: b64(d.CredentialID)})
		}
	} else {
		if p.personName, err = box.CleanName("your name", in.PersonName); err != nil {
			s.fail(w, r, bad(err.Error()))
			return
		}
		if p.personaName, err = box.CleanName("the persona's name", in.PersonaName); err != nil {
			s.fail(w, r, bad(err.Error()))
			return
		}
		// The id is chosen now because the passkey is made for it.
		p.personID = box.NewID()
	}
	id, err := s.pending.put(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id,
		"publicKey": map[string]any{
			"challenge": b64(p.challenge),
			"rp":        map[string]string{"id": s.rpID, "name": "fintan"},
			"user": map[string]string{
				"id": b64([]byte(p.personID)), "name": p.personName, "displayName": p.personName,
			},
			// ML-DSA-65 first, which an authenticator that can make one
			// does, and ES256, which every platform authenticator makes.
			"pubKeyCredParams": credParams(),
			// A discoverable credential, so signing in starts from the
			// passkey the browser offers and nobody types a name.
			"authenticatorSelection": map[string]any{
				"residentKey": "required", "requireResidentKey": true, "userVerification": "required",
			},
			"attestation":        "none",
			"excludeCredentials": exclude,
			// Asked as the passkey is made: some security keys give a
			// secret only from a passkey made while asking.
			"extensions": prfExtension(),
			"timeout":    int(challengeTTL / time.Millisecond),
		},
	})
}

func (s *Server) handleJoinFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID                string `json:"id"`
		AttestationObject string `json:"attestationObject"`
		ClientDataJSON    string `json:"clientDataJSON"`
		PRF               string `json:"prf"`
		secretJSON
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p, ok := s.pending.take(in.ID, pendJoin)
	if !ok {
		s.fail(w, r, errExpired)
		return
	}
	att, err1 := unb64(in.AttestationObject)
	cdj, err2 := unb64(in.ClientDataJSON)
	if err1 != nil || err2 != nil {
		s.fail(w, r, bad("the passkey's answer could not be read"))
		return
	}
	reg, err := webauthn.VerifyRegistration(att, cdj, s.expected(p.challenge))
	if err != nil {
		s.log.Info("passkey registration refused", "err", err)
		s.fail(w, r, bad("the passkey could not be registered"))
		return
	}
	arrival := box.Arrival{
		PersonID: p.personID, PersonName: p.personName, DeviceName: p.deviceName,
		Credential: reg.CredentialID, PublicKey: reg.COSEKey, SignCount: reg.SignCount,
	}
	if box.ValidPRF(in.PRF) {
		arrival.PRF = in.PRF
	}
	// A device link made from a narrowed device makes a device with the same
	// reach. The link remembers which device made it.
	if l, err := s.d.Box.Link(p.token); err == nil && l.Kind == box.LinkDevice {
		maker, err := s.d.Box.Device(l.Note)
		if err != nil || maker.Person != l.Person {
			// The device that made the link is gone. What reach it meant to
			// hand on can no longer be known, so the link is not honoured.
			s.fail(w, r, box.ErrLinkSpent)
			return
		}
		arrival.Narrowed, arrival.Personas = maker.Narrowed, maker.Personas
	}
	recovering := false
	if l, err := s.d.Box.Link(p.token); err == nil {
		recovering = l.Kind == box.LinkRecover
	}
	d, person, created, err := s.d.Box.Redeem(p.token, arrival)
	if err != nil {
		if errors.Is(err, box.ErrPasskeyTaken) {
			err = conflict(err.Error())
		}
		s.fail(w, r, err)
		return
	}
	home, err := s.d.Home(person.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if recovering {
		// The link signed out every device this person had. Whoever arrives
		// by it starts locked, and opens what was said with the recovery
		// key or not at all: the operator, who makes these links, cannot
		// use one to read over the shoulder of somebody who is signed in.
		home.Lock()
	}
	if created {
		// Joining creates the person's first persona. If this fails they are
		// still on the box and signed in, and can make one from the page.
		if _, err := home.Store.CreatePersona(p.personaName, ""); err != nil {
			s.log.Error("could not create a new person's first persona", "err", err)
		}
	}
	token, expires, err := s.d.Box.NewSession(d.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.endReplaced(r, d.ID)
	s.setSession(w, token, expires)
	s.log.Info("a device was added", "person", person.ID, "device", d.ID, "new_person", created)
	// A new person's key is made from the first secret their device gives.
	// A further device is given its copy here if its person has the key
	// open, which the approval that made the link a moment ago saw to.
	lock, err := s.offer(home, d, in.secretJSON)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeLock(w, lock)
}

// ---- signing in ----

func (s *Server) handleSigninBegin(w http.ResponseWriter, r *http.Request) {
	var in struct{}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	id, challenge := s.signins.begin()
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id,
		"publicKey": map[string]any{
			"challenge":        b64(challenge),
			"rpId":             s.rpID,
			"userVerification": "required",
			"extensions":       prfExtension(),
			"timeout":          int(challengeTTL / time.Millisecond),
		},
	})
}

type assertionJSON struct {
	ID                string `json:"id"`
	CredentialID      string `json:"credentialId"`
	AuthenticatorData string `json:"authenticatorData"`
	ClientDataJSON    string `json:"clientDataJSON"`
	Signature         string `json:"signature"`
	// PRF is what the passkey answered when asked for a secret.
	PRF string `json:"prf"`
	secretJSON
}

func (a assertionJSON) decode() (cred []byte, as webauthn.Assertion, err error) {
	if cred, err = unb64(a.CredentialID); err != nil {
		return
	}
	if as.AuthenticatorData, err = unb64(a.AuthenticatorData); err != nil {
		return
	}
	if as.ClientDataJSON, err = unb64(a.ClientDataJSON); err != nil {
		return
	}
	as.Signature, err = unb64(a.Signature)
	return
}

// errSignin is the one answer to every failed sign-in. An unknown passkey, a
// bad signature and a stale challenge read the same, so the answer cannot be
// used to learn which passkeys are registered here.
var errSignin = userError{http.StatusUnauthorized, "that passkey did not sign you in"}

func (s *Server) handleSigninFinish(w http.ResponseWriter, r *http.Request) {
	var in assertionJSON
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	challenge, ok := s.signins.challenge(in.ID)
	if !ok {
		s.fail(w, r, errSignin)
		return
	}
	cred, as, err := in.decode()
	if err != nil {
		s.fail(w, r, errSignin)
		return
	}
	d, err := s.d.Box.DeviceByCredential(cred)
	if err != nil {
		s.fail(w, r, errSignin)
		return
	}
	count, err := webauthn.VerifyAssertion(as, d.PublicKey, d.SignCount, s.expected(challenge))
	if err != nil {
		s.log.Info("sign-in refused", "device", d.ID, "err", err)
		s.fail(w, r, errSignin)
		return
	}
	if !s.signins.spend(in.ID) {
		s.log.Info("sign-in refused", "device", d.ID, "err", "its challenge was already used")
		s.fail(w, r, errSignin)
		return
	}
	if err := s.d.Box.TouchDevice(d.ID, count); err != nil {
		s.fail(w, r, err)
		return
	}
	s.notePRF(d, in.PRF)
	token, expires, err := s.d.Box.NewSession(d.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.endReplaced(r, d.ID)
	s.setSession(w, token, expires)
	home, err := s.d.Home(d.Person)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Signing in is also unlocking, with the one touch.
	lock, err := s.offer(home, d, in.secretJSON)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeLock(w, lock)
}

// endReplaced ends the session this browser's cookie holds, which the one
// just made for device takes the place of. Left, it would last its month
// with nobody holding it, and count as its person being signed in. It is
// ended after the new one is made, so a person signing in again is never
// for a moment signed in nowhere. On a shared browser it may be somebody
// else's, whose key is dropped if that was the last of theirs.
func (s *Server) endReplaced(r *http.Request, device string) {
	old, err := s.session(r)
	if err != nil {
		return
	}
	if err := s.d.Box.EndSession(old.token); err != nil {
		s.log.Warn("could not end the session a sign-in replaced", "device", old.device.ID, "err", err)
		return
	}
	// The same device is still signed in, by the session just made.
	if old.device.ID != device {
		old.home.SessionEnded(old.device.ID)
	}
}

func (s *Server) handleSignout(w http.ResponseWriter, r *http.Request, a *authn) {
	if err := s.d.Box.EndSession(a.token); err != nil {
		s.fail(w, r, err)
		return
	}
	a.home.SessionEnded(a.device.ID)
	s.clearSession(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- unlocking ----

// A device that is signed in and locked has a session and no key: its
// person has been away, signed out everywhere else, or the box restarted.
// Unlocking is a passkey ceremony like an approval, bound to the device
// that asked, that approves nothing. What it is for is the secret that
// comes back with it.

// startAgainSentence is what a person reads before giving up on a key
// nothing can open.
func startAgainSentence() string {
	return "Start again with a new key. Every conversation you have had here is deleted, because nothing you have can open them. " +
		"So is every secret you keep here, for the same reason, and a task that was given one runs nothing until you change it. " +
		"What your personas remember, what you wrote about yourself, your calendar, your reminders, your tasks and any files you kept stay. This cannot be undone."
}

// errHasRecoveryKey refuses starting again to a person who kept a recovery
// key. The key opens what they said, so nothing is beyond reach, and a link
// for getting back in is made by the operator: if that link could also
// delete everything and begin anew, whoever opened it would hold the person's
// account with no key of theirs asked for. With a recovery key, the key is
// the only way back.
var errHasRecoveryKey = forbidden("you kept a recovery key, and it opens what you said here: type it on this device. Starting again is for somebody who chose to keep none")

func (s *Server) handleUnlockBegin(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		// StartAgain asks to give up on the key and what it sealed. It is
		// said here, bound to the challenge, and shown back as a sentence,
		// as an approval is.
		StartAgain bool `json:"startAgain"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p := &pending{kind: pendUnlock, device: a.device.ID}
	summary := ""
	if in.StartAgain {
		// A device limited to some personas is limited because it may be
		// lost. It does not get to delete everything.
		if a.device.Narrowed {
			s.fail(w, r, errNarrowed)
			return
		}
		if a.home.Unlocked() {
			s.fail(w, r, conflict("your conversations are open; there is nothing to start again from"))
			return
		}
		choice, _, err := a.home.Recovery()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if choice == box.RecoveryKey {
			s.fail(w, r, errHasRecoveryKey)
			return
		}
		p.action, summary = "start-again", startAgainSentence()
	}
	id, err := s.pending.put(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      id,
		"summary": summary,
		"publicKey": map[string]any{
			"challenge":        b64(p.challenge),
			"rpId":             s.rpID,
			"allowCredentials": []credentialDescriptor{{Type: "public-key", ID: b64(a.device.CredentialID)}},
			"userVerification": "required",
			"extensions":       prfExtension(),
			"timeout":          int(challengeTTL / time.Millisecond),
		},
	})
}

var errUnlock = userError{http.StatusForbidden, "the passkey did not unlock this"}

func (s *Server) handleUnlockFinish(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		assertionJSON
		// RecoveryKey is the recovery key as its person typed it, on a
		// device that has nothing else to open the key with.
		RecoveryKey string `json:"recoveryKey"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p, ok := s.pending.take(in.ID, pendUnlock)
	if !ok {
		s.fail(w, r, errExpired)
		return
	}
	cred, as, err := in.decode()
	if p.device != a.device.ID || err != nil || string(cred) != string(a.device.CredentialID) {
		s.fail(w, r, errUnlock)
		return
	}
	count, err := webauthn.VerifyAssertion(as, a.device.PublicKey, a.device.SignCount, s.expected(p.challenge))
	if err != nil {
		s.log.Info("unlock refused", "device", a.device.ID, "err", err)
		s.fail(w, r, errUnlock)
		return
	}
	if err := s.d.Box.TouchDevice(a.device.ID, count); err != nil {
		s.fail(w, r, err)
		return
	}
	s.notePRF(a.device, in.PRF)
	if p.action == "start-again" {
		secret, from := in.read()
		defer clear(secret)
		if secret == nil {
			s.fail(w, r, bad("this device gave nothing to make a new key from"))
			return
		}
		// Asked again of the device as it now is: one limited or given a
		// recovery key since it began is refused here as it would be there.
		err := a.home.StartAgain(a.device, secret, from)
		switch {
		case errors.Is(err, daemon.ErrLimitedDevice):
			err = errNarrowed
		case errors.Is(err, daemon.ErrHasRecoveryKey):
			err = errHasRecoveryKey
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.log.Info("a person started again with a new key", "person", a.person.ID, "device", a.device.ID)
		writeLock(w, daemon.LockNone)
		return
	}
	if in.RecoveryKey != "" {
		if err := a.home.OpenWithRecoveryKey(a.device, in.RecoveryKey); errors.Is(err, daemon.ErrNotTheKey) {
			s.fail(w, r, forbidden("that is not your recovery key"))
			return
		} else if err != nil {
			s.fail(w, r, err)
			return
		}
		s.log.Info("a recovery key was used", "person", a.person.ID, "device", a.device.ID)
		// It has shown that it is its person's, and is given a copy of the
		// key of its own below.
		a.device.Recovering = false
	}
	lock, err := s.offer(a.home, a.device, in.secretJSON)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeLock(w, lock)
}

// credParams is the key types a registration offers, in the order the
// verifier prefers them.
func credParams() []map[string]any {
	out := make([]map[string]any, 0, len(webauthn.Algorithms))
	for _, alg := range webauthn.Algorithms {
		out = append(out, map[string]any{"type": "public-key", "alg": alg})
	}
	return out
}
