// SPDX-License-Identifier: AGPL-3.0-or-later

package box

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "box.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func arrive(t *testing.T, s *Store, kind, person, name string) (Device, Person) {
	t.Helper()
	tok, err := s.NewLink(kind, person, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	d, p, _, err := s.Redeem(tok, Arrival{PersonName: name, DeviceName: name + "'s laptop",
		Credential: []byte(NewID()), PublicKey: []byte("key")})
	if err != nil {
		t.Fatal(err)
	}
	return d, p
}

func TestSetupLinkMakesTheOperatorOnce(t *testing.T) {
	s := open(t)
	tok, err := s.NewLink(LinkSetup, "", "", SetupLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := s.Link(tok); err != nil || l.Kind != LinkSetup {
		t.Fatalf("Link = %+v, %v", l, err)
	}
	d, p, created, err := s.Redeem(tok, Arrival{PersonName: "Ada", DeviceName: "laptop",
		Credential: []byte("c1"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	if !created || !p.Operator || d.Person != p.ID || d.Class != ClassFull {
		t.Fatalf("created=%v person=%+v device=%+v", created, p, d)
	}
	if _, _, _, err := s.Redeem(tok, Arrival{PersonName: "Eve", DeviceName: "x",
		Credential: []byte("c2"), PublicKey: []byte("k")}); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("second use of a link: %v, want ErrLinkSpent", err)
	}
}

// A setup link minted while the box was empty must stop working the moment
// somebody else becomes the operator, or it would mint a second one.
func TestSetupLinkDiesOnceTheBoxHasAnOperator(t *testing.T) {
	s := open(t)
	stale, err := s.NewLink(LinkSetup, "", "", SetupLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	// A second setup link replaces the first.
	fresh, err := s.NewLink(LinkSetup, "", "", SetupLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Link(stale); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("replaced setup link still reads: %v", err)
	}
	if _, _, _, err := s.Redeem(fresh, Arrival{PersonName: "Ada", DeviceName: "d",
		Credential: []byte("c"), PublicKey: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	// Forge the situation the Link check exists for: an unused setup row on a
	// box that already has people.
	late, err := s.NewLink(LinkSetup, "", "", SetupLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Link(late); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("setup link on a populated box reads: %v", err)
	}
	if _, _, _, err := s.Redeem(late, Arrival{PersonName: "Eve", DeviceName: "d",
		Credential: []byte("c9"), PublicKey: []byte("k")}); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("setup link on a populated box redeems: %v", err)
	}
	people, _ := s.People()
	if len(people) != 1 {
		t.Fatalf("people = %d, want 1", len(people))
	}
}

func TestInviteMakesAnOrdinaryPerson(t *testing.T) {
	s := open(t)
	_, op := arrive(t, s, LinkSetup, "", "Ada")
	_, p := arrive(t, s, LinkInvite, op.ID, "Grace")
	if p.Operator {
		t.Fatal("an invited person became an operator")
	}
	if p.ID == op.ID {
		t.Fatal("invite reused the inviter's person")
	}
}

func TestDeviceLinkAddsToItsPerson(t *testing.T) {
	s := open(t)
	_, p := arrive(t, s, LinkSetup, "", "Ada")
	tok, err := s.NewLink(LinkDevice, p.ID, "", DeviceLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	d, got, created, err := s.Redeem(tok, Arrival{PersonName: "ignored", DeviceName: "phone",
		Credential: []byte("phone"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	if created || got.ID != p.ID || got.Name != "Ada" || d.Person != p.ID {
		t.Fatalf("created=%v person=%+v device=%+v", created, got, d)
	}
	ds, _ := s.Devices(p.ID)
	if len(ds) != 2 {
		t.Fatalf("devices = %d, want 2", len(ds))
	}
}

func TestExpiredLinkIsSpent(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.SetClock(func() time.Time { return now })
	tok, _ := s.NewLink(LinkInvite, "x", "", time.Hour)
	now = now.Add(2 * time.Hour)
	if _, err := s.Link(tok); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("expired link reads: %v", err)
	}
	if _, _, _, err := s.Redeem(tok, Arrival{PersonName: "a", DeviceName: "d",
		Credential: []byte("c"), PublicKey: []byte("k")}); !errors.Is(err, ErrLinkSpent) {
		t.Fatalf("expired link redeems: %v", err)
	}
}

// Two browsers racing on one link: exactly one arrives.
func TestRedeemRace(t *testing.T) {
	s := open(t)
	_, op := arrive(t, s, LinkSetup, "", "Ada")
	tok, _ := s.NewLink(LinkInvite, op.ID, "", time.Hour)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range 8 {
		wg.Go(func() {
			_, _, _, err := s.Redeem(tok, Arrival{PersonName: "p", DeviceName: "d",
				Credential: []byte{byte(i), 1, 2}, PublicKey: []byte("k")})
			if err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d redemptions succeeded, want 1", won)
	}
	if n, _ := s.CountPeople(); n != 2 {
		t.Fatalf("people = %d, want 2", n)
	}
}

func TestDuplicateCredentialRefusedAndLinkKept(t *testing.T) {
	s := open(t)
	d, p := arrive(t, s, LinkSetup, "", "Ada")
	tok, _ := s.NewLink(LinkDevice, p.ID, "", time.Hour)
	if _, _, _, err := s.Redeem(tok, Arrival{DeviceName: "again",
		Credential: d.CredentialID, PublicKey: []byte("k")}); err == nil {
		t.Fatal("a passkey was registered twice")
	}
	// The failed attempt rolled back, so the link is still good.
	if _, err := s.Link(tok); err != nil {
		t.Fatalf("link spent by a failed redeem: %v", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.SetClock(func() time.Time { return now })
	d, p := arrive(t, s, LinkSetup, "", "Ada")
	tok, _, err := s.NewSession(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	gd, gp, err := s.Session(tok)
	if err != nil || gd.ID != d.ID || gp.ID != p.ID {
		t.Fatalf("Session = %+v %+v %v", gd, gp, err)
	}
	if _, _, err := s.Session("not-a-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
	if _, _, err := s.Session(""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty token: %v", err)
	}
	now = now.Add(SessionTTL + time.Minute)
	if _, _, err := s.Session(tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}
	now = now.Add(-SessionTTL)
	tok2, _, _ := s.NewSession(d.ID)
	if err := s.EndSession(tok2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(tok2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ended session: %v", err)
	}
}

func TestRemovingADeviceEndsItsSessions(t *testing.T) {
	s := open(t)
	d1, p := arrive(t, s, LinkSetup, "", "Ada")
	if err := s.RemoveDevice(p.ID, d1.ID); err == nil {
		t.Fatal("removed a person's only device")
	}
	tok, _ := s.NewLink(LinkDevice, p.ID, "", time.Hour)
	d2, _, _, err := s.Redeem(tok, Arrival{DeviceName: "phone", Credential: []byte("c2"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, _ := s.NewSession(d2.ID)
	if err := s.RemoveDevice(p.ID, d2.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(sess); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session survived its device: %v", err)
	}
}

func TestRemoveDeviceIsScopedToItsPerson(t *testing.T) {
	s := open(t)
	_, ada := arrive(t, s, LinkSetup, "", "Ada")
	gd, grace := arrive(t, s, LinkInvite, ada.ID, "Grace")
	// Give Grace a second device so the last-device rule is not what refuses.
	tok, _ := s.NewLink(LinkDevice, grace.ID, "", time.Hour)
	if _, _, _, err := s.Redeem(tok, Arrival{DeviceName: "p", Credential: []byte("g2"), PublicKey: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDevice(ada.ID, gd.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("one person removed another's device: %v", err)
	}
	if err := s.SetDevicePersonas(ada.ID, gd.ID, false, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("one person narrowed another's device: %v", err)
	}
}

func TestNarrowingAndReach(t *testing.T) {
	s := open(t)
	_, p := arrive(t, s, LinkSetup, "", "Ada")
	d, _ := arrive(t, s, LinkDevice, p.ID, "Ada")
	if !d.Reaches("anything") {
		t.Fatal("a new device should reach every persona")
	}
	if err := s.SetDevicePersonas(p.ID, d.ID, false, []string{"work"}); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Device(d.ID)
	if !d.Reaches("work") || d.Reaches("home") {
		t.Fatalf("narrowed device reach wrong: %+v", d)
	}
	for _, c := range []struct {
		all      bool
		personas []string
		want     bool
	}{
		{false, []string{"work"}, false},
		{false, nil, false},
		{false, []string{"work", "home"}, true},
		{false, []string{"home"}, true},
		{true, nil, true},
	} {
		if got := Widens(d, c.all, c.personas); got != c.want {
			t.Errorf("Widens(all=%v, %v) = %v, want %v", c.all, c.personas, got, c.want)
		}
	}
	if err := s.SetDevicePersonas(p.ID, d.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Device(d.ID)
	if d.Narrowed || !d.Reaches("home") {
		t.Fatalf("widened device: %+v", d)
	}
	if Widens(d, false, []string{"work"}) {
		t.Error("narrowing an unnarrowed device reported as widening")
	}
}

func TestCleanName(t *testing.T) {
	if _, err := CleanName("name", "  "); err == nil {
		t.Error("blank name accepted")
	}
	if _, err := CleanName("name", "a\nb"); err == nil {
		t.Error("newline accepted")
	}
	if got, err := CleanName("name", "  Ada  "); err != nil || got != "Ada" {
		t.Errorf("CleanName = %q, %v", got, err)
	}
}

// A device added from a narrowed device starts with the same reach, and a
// new person's first device is never narrowed whatever the arrival says.
func TestArrivalNarrowing(t *testing.T) {
	s := open(t)
	_, p := arrive(t, s, LinkSetup, "", "Ada")
	tok, _ := s.NewLink(LinkDevice, p.ID, "", time.Hour)
	d, _, _, err := s.Redeem(tok, Arrival{DeviceName: "work laptop", Credential: []byte("w"), PublicKey: []byte("k"),
		Narrowed: true, Personas: []string{"work"}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Device(d.ID)
	if !got.Narrowed || !got.Reaches("work") || got.Reaches("home") {
		t.Fatalf("inherited reach = %+v", got)
	}
	tok, _ = s.NewLink(LinkInvite, p.ID, "", time.Hour)
	d2, _, created, err := s.Redeem(tok, Arrival{PersonName: "Grace", DeviceName: "d", Credential: []byte("g"), PublicKey: []byte("k"),
		Narrowed: true})
	if err != nil || !created {
		t.Fatal(err)
	}
	if got, _ := s.Device(d2.ID); got.Narrowed {
		t.Fatal("a new person's first device was narrowed")
	}
}

// The path that takes no passkey only ever takes reach away, and the last
// device that reaches everything is neither narrowed nor removed: nothing a
// person could do afterwards would get that reach back.
func TestNarrowDeviceOnlyNarrowsAndKeepsOneFullDevice(t *testing.T) {
	s := open(t)
	first, p := arrive(t, s, LinkSetup, "", "Ada")
	second, _ := arrive(t, s, LinkDevice, p.ID, "Ada")

	if err := s.NarrowDevice(p.ID, second.ID, []string{"work", "home"}); err != nil {
		t.Fatal(err)
	}
	if err := s.NarrowDevice(p.ID, second.ID, []string{"work"}); err != nil {
		t.Fatal(err)
	}
	for _, wider := range [][]string{{"work", "home"}, {"home"}} {
		if err := s.NarrowDevice(p.ID, second.ID, wider); !errors.Is(err, ErrWidens) {
			t.Fatalf("NarrowDevice(%v) = %v, want ErrWidens", wider, err)
		}
	}
	if d, _ := s.Device(second.ID); !d.Narrowed || !d.Reaches("work") || d.Reaches("home") {
		t.Fatalf("reach after refused widenings = %+v", d)
	}

	// The first device is now the only one that reaches everything.
	if err := s.NarrowDevice(p.ID, first.ID, nil); !errors.Is(err, ErrLastFull) {
		t.Fatalf("narrowed the last full device: %v", err)
	}
	if err := s.SetDevicePersonas(p.ID, first.ID, false, []string{"work"}); !errors.Is(err, ErrLastFull) {
		t.Fatalf("narrowed the last full device through the touch path: %v", err)
	}
	if err := s.RemoveDevice(p.ID, first.ID); !errors.Is(err, ErrLastFull) {
		t.Fatalf("removed the last full device: %v", err)
	}
	// A device that came by a recover link and has opened nothing is not
	// another that reaches everything.
	if _, err := s.db.Exec(`UPDATE devices SET narrowed = 0, recovering = 1 WHERE id = ?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDevice(p.ID, first.ID); !errors.Is(err, ErrLastFull) {
		t.Fatalf("removed the last device that reaches anything: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE devices SET narrowed = 1, recovering = 0 WHERE id = ?`, second.ID); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Device(first.ID); d.Narrowed {
		t.Fatal("the last full device was narrowed")
	}
	// A narrowed device can go; so can a full one once another is full.
	if err := s.SetDevicePersonas(p.ID, second.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDevice(p.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.NarrowDevice(p.ID, "nope", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("NarrowDevice on an unknown device = %v", err)
	}
	other, q := arrive(t, s, LinkInvite, p.ID, "Grace")
	_ = q
	if err := s.NarrowDevice(p.ID, other.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("one person narrowed another's device: %v", err)
	}
}

// A device that joined before the box asked its passkey for a secret reads
// as not asked, and one that joins now as asked.
func TestADeviceKeepsWhatItsPasskeyAnswered(t *testing.T) {
	s := open(t)
	tok, err := s.NewLink(LinkSetup, "", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	d, _, _, err := s.Redeem(tok, Arrival{PersonName: "Ada", DeviceName: "laptop", Credential: []byte("c1"), PublicKey: []byte("k"), PRF: PRFEnabled})
	if err != nil {
		t.Fatal(err)
	}
	if d.PRF != PRFEnabled || !d.PRFAsked {
		t.Fatalf("new device: prf %q, asked %v", d.PRF, d.PRFAsked)
	}
	if err := s.SetDevicePRF(d.ID, PRFYes); err != nil {
		t.Fatal(err)
	}
	// What a row from before the columns existed holds.
	if _, err := s.db.Exec(`UPDATE devices SET prf = '', prf_asked = 0 WHERE id = ?`, d.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.DeviceByCredential([]byte("c1"))
	if err != nil {
		t.Fatal(err)
	}
	if got.PRF != PRFUnknown || got.PRFAsked {
		t.Fatalf("old device: prf %q, asked %v", got.PRF, got.PRFAsked)
	}
	for _, bad := range []string{"", "maybe", "YES"} {
		if ValidPRF(bad) {
			t.Fatalf("%q is taken for an answer", bad)
		}
	}
}

// A person's keys are filed once, with the first copy that opens them, and
// a device's copy goes when the device does.
func TestAPersonsKeysAndTheirCopies(t *testing.T) {
	s := open(t)
	tok, _ := s.NewLink(LinkSetup, "", "", time.Hour)
	laptop, p, _, err := s.Redeem(tok, Arrival{PersonName: "Ada", DeviceName: "laptop", Credential: []byte("c1"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersonKeys(p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("keys before any were made: %v", err)
	}
	keys := PersonKeys{Person: p.ID, PublicKey: []byte("pub"), PrivateSealed: []byte("sealed")}
	if created, err := s.CreatePersonKeys(keys, KeyWrap{Device: laptop.ID, Kind: WrapPasskey, Wrapped: []byte("w1")}); err != nil || !created {
		t.Fatalf("create: %v, %v", created, err)
	}
	other := PersonKeys{Person: p.ID, PublicKey: []byte("other"), PrivateSealed: []byte("other")}
	if created, err := s.CreatePersonKeys(other, KeyWrap{Device: laptop.ID, Kind: WrapDevice, Wrapped: []byte("w2")}); err != nil || created {
		t.Fatalf("a second set of keys: %v, %v", created, err)
	}
	got, err := s.PersonKeys(p.ID)
	if err != nil || string(got.PublicKey) != "pub" {
		t.Fatalf("keys = %+v, %v", got, err)
	}
	if w, err := s.DeviceKeyWraps(laptop.ID, WrapPasskey); err != nil || len(w) != 1 || string(w[0].Wrapped) != "w1" {
		t.Fatalf("the refused keys replaced the copy: %+v, %v", w, err)
	}
	if w, _ := s.DeviceKeyWraps(laptop.ID, WrapDevice); len(w) != 0 {
		t.Fatalf("the refused keys left a copy: %+v", w)
	}

	link, _ := s.NewLink(LinkDevice, p.ID, laptop.ID, time.Hour)
	phone, _, _, err := s.Redeem(link, Arrival{DeviceName: "phone", Credential: []byte("c2"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	if has, err := s.HasKeyWrap(phone.ID); err != nil || has {
		t.Fatalf("a new device has a copy: %v, %v", has, err)
	}

	// One passkey is used in several browsers. Each that keeps a key has
	// its own copy, and none of them replaces the passkey's or another's.
	for _, w := range []string{"firefox", "borrowed"} {
		if err := s.SetKeyWrap(KeyWrap{Device: phone.ID, Kind: WrapDevice, Wrapped: []byte(w)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []string{"first", "second"} {
		if err := s.SetKeyWrap(KeyWrap{Device: phone.ID, Kind: WrapPasskey, Wrapped: []byte(w)}); err != nil {
			t.Fatal(err)
		}
	}
	if w, _ := s.DeviceKeyWraps(phone.ID, WrapPasskey); len(w) != 1 || string(w[0].Wrapped) != "second" {
		t.Fatalf("the passkey's copy was not replaced by the passkey's: %+v", w)
	}
	kept, err := s.DeviceKeyWraps(phone.ID, WrapDevice)
	if err != nil || len(kept) != 2 {
		t.Fatalf("the browsers' copies = %+v, %v", kept, err)
	}
	wraps, err := s.KeyWraps(p.ID)
	if err != nil || len(wraps) != 2 || wraps[phone.ID] != (Unlocks{Passkey: true, Browsers: 2}) || wraps[laptop.ID] != (Unlocks{Passkey: true}) {
		t.Fatalf("wraps = %v, %v", wraps, err)
	}

	// A passkey carried between borrowed machines leaves a copy in each.
	// Only so many are kept, and the one forgotten is the one that has
	// gone longest without opening the key, not the one made first.
	at := func(minute int) { s.now = func() time.Time { return time.Date(2031, 1, 1, 0, minute, 0, 0, time.UTC) } }
	for i := 0; i < BrowsersKept; i++ {
		at(i)
		if err := s.SetKeyWrap(KeyWrap{Device: phone.ID, Kind: WrapDevice, Wrapped: []byte{byte(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	kept, _ = s.DeviceKeyWraps(phone.ID, WrapDevice)
	if len(kept) != BrowsersKept {
		t.Fatalf("%d browsers' copies kept, want %d", len(kept), BrowsersKept)
	}
	first := kept[len(kept)-1]
	if string(first.Wrapped) != string([]byte{0}) {
		t.Fatalf("the copies from before were not the ones forgotten: last is %q", first.Wrapped)
	}
	at(100)
	if err := s.KeyWrapUsed(first.ID); err != nil {
		t.Fatal(err)
	}
	at(101)
	if err := s.SetKeyWrap(KeyWrap{Device: phone.ID, Kind: WrapDevice, Wrapped: []byte("newest")}); err != nil {
		t.Fatal(err)
	}
	kept, _ = s.DeviceKeyWraps(phone.ID, WrapDevice)
	var held, dropped bool
	for _, w := range kept {
		held = held || w.ID == first.ID
		dropped = dropped || string(w.Wrapped) == string([]byte{1})
	}
	if len(kept) != BrowsersKept || !held || dropped {
		t.Fatalf("kept %d, the one just used held = %v, the one unused longest still there = %v", len(kept), held, dropped)
	}
	if w, _ := s.DeviceKeyWraps(phone.ID, WrapPasskey); len(w) != 1 {
		t.Fatalf("forgetting browsers took the passkey's copy: %+v", w)
	}

	if err := s.RemoveDevice(p.ID, phone.ID); err != nil {
		t.Fatal(err)
	}
	if has, _ := s.HasKeyWrap(phone.ID); has {
		t.Fatal("a removed device's copy is still there")
	}
}

func TestCountSessionsLeavesOutTheExpired(t *testing.T) {
	s := open(t)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	tok, _ := s.NewLink(LinkSetup, "", "", time.Hour)
	d, p, _, err := s.Redeem(tok, Arrival{PersonName: "Ada", DeviceName: "laptop", Credential: []byte("c1"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := s.NewSession(d.ID)
	if _, _, err := s.NewSession(d.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountSessions(p.ID); n != 2 {
		t.Fatalf("sessions = %d, want 2", n)
	}
	if err := s.EndSession(first); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountSessions(p.ID); n != 1 {
		t.Fatalf("sessions after signing out of one = %d", n)
	}
	now = now.Add(SessionTTL + time.Minute)
	if n, _ := s.CountSessions(p.ID); n != 0 {
		t.Fatalf("an expired session was counted: %d", n)
	}

	// Signing in again and again keeps the newest few, not every one.
	var toks []string
	for range SessionsPerDevice + 2 {
		tok, _, err := s.NewSession(d.ID)
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, tok)
	}
	if n, _ := s.CountSessions(p.ID); n != SessionsPerDevice {
		t.Fatalf("sessions after %d sign-ins = %d, want %d", len(toks), n, SessionsPerDevice)
	}
	for i, tok := range toks {
		_, _, err := s.Session(tok)
		if kept := i >= 2; kept != (err == nil) {
			t.Errorf("sign-in %d: kept = %v, err = %v", i, kept, err)
		}
	}
}

// A person's range of users is given once, is nobody else's, and is kept
// when containers are taken back.
func TestCellsGiveEachPersonARangeOfTheirOwn(t *testing.T) {
	s := open(t)
	_, ada := arrive(t, s, LinkSetup, "", "Ada")
	_, grace := arrive(t, s, LinkInvite, "", "Grace")
	_, tim := arrive(t, s, LinkInvite, "", "Tim")

	if _, on, held, err := s.Cells(ada.ID); err != nil || on || held {
		t.Fatalf("before anything is given: on=%v held=%v err=%v", on, held, err)
	}
	a, err := s.GiveCells(ada.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.GiveCells(grace.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if a == g {
		t.Fatalf("two people share the range %d", a)
	}
	if _, err := s.GiveCells(tim.ID, 2); !errors.Is(err, ErrNoRange) {
		t.Fatalf("a third person was given one of two ranges: %v", err)
	}
	if _, on, held, _ := s.Cells(tim.ID); on || held {
		t.Error("somebody refused a range holds one")
	}

	if err := s.TakeCells(ada.ID); err != nil {
		t.Fatal(err)
	}
	if r, on, held, _ := s.Cells(ada.ID); on || !held || r != a {
		t.Errorf("after taking back: range=%d on=%v held=%v, want the range kept and off", r, on, held)
	}
	// Taking back frees nothing for somebody else.
	if _, err := s.GiveCells(tim.ID, 2); !errors.Is(err, ErrNoRange) {
		t.Errorf("a range taken back from one person was handed to another: %v", err)
	}
	again, err := s.GiveCells(ada.ID, 2)
	if err != nil || again != a {
		t.Errorf("given again: range %d, %v, want %d", again, err, a)
	}
	if _, on, _, _ := s.Cells(ada.ID); !on {
		t.Error("given again and still off")
	}
}

// A device's signature counter only rises, in whatever order two verified
// assertions come to be written.
func TestTheSignCounterOnlyRises(t *testing.T) {
	s := open(t)
	tok, err := s.NewLink(LinkSetup, "", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	d, _, _, err := s.Redeem(tok, Arrival{PersonName: "Ada", DeviceName: "laptop", Credential: []byte("c1"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range []uint32{7, 5} {
		if err := s.TouchDevice(d.ID, count); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DeviceByCredential([]byte("c1"))
	if err != nil {
		t.Fatal(err)
	}
	if got.SignCount != 7 {
		t.Errorf("the counter is %d after 7 and then 5, want 7", got.SignCount)
	}
}
