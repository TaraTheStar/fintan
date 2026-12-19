// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/seal"
)

// handClock is a clock a test moves by hand. A sleep on it lasts until its
// context ends, so the box's loops stay out of the way.
type handClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *handClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *handClock) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

func (c *handClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// deviceOf is a person's first device.
func deviceOf(t *testing.T, d *Daemon, person string) box.Device {
	t.Helper()
	devs, err := d.Box.Devices(person)
	if err != nil || len(devs) == 0 {
		t.Fatalf("no device for %s: %v", person, err)
	}
	return devs[0]
}

// anotherDevice gives a person a further device, the way a device link
// does.
func anotherDevice(t *testing.T, d *Daemon, person, name string) box.Device {
	t.Helper()
	tok, err := d.Box.NewLink(box.LinkDevice, person, deviceOf(t, d, person).ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dev, _, _, err := d.Box.Redeem(tok, box.Arrival{DeviceName: name, Credential: []byte(person + name), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

func offer(t *testing.T, h *Home, dev box.Device, secret []byte) string {
	t.Helper()
	lock, err := h.Offer(dev, secret, box.WrapPasskey)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func lockState(t *testing.T, h *Home, dev box.Device) string {
	t.Helper()
	lock, err := h.LockState(dev)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

// heldKey is the data key a Home holds, copied, or nil.
func heldKey(h *Home) []byte {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	return bytes.Clone(h.data)
}

func TestTheFirstSecretMakesAPersonsKey(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	dev := deviceOf(t, d, id)
	if h.Unlocked() || lockState(t, h, dev) != LockNew {
		t.Fatalf("a person with no key: unlocked %v, lock %q", h.Unlocked(), lockState(t, h, dev))
	}
	if lock := offer(t, h, dev, nil); lock != LockNew {
		t.Fatalf("a touch with no secret: %q", lock)
	}
	secret := seal.NewKey()
	if lock := offer(t, h, dev, secret); lock != LockNone || !h.Unlocked() {
		t.Fatalf("the first secret: lock %q, unlocked %v", lock, h.Unlocked())
	}
	key := heldKey(h)
	if len(key) != seal.KeySize {
		t.Fatalf("held key is %d bytes", len(key))
	}

	h.Lock()
	if h.Unlocked() || heldKey(h) != nil || lockState(t, h, dev) != LockTouch {
		t.Fatalf("after locking: unlocked %v, lock %q", h.Unlocked(), lockState(t, h, dev))
	}
	if lock := offer(t, h, dev, seal.NewKey()); lock != LockOther || h.Unlocked() {
		t.Fatalf("another secret: lock %q, unlocked %v", lock, h.Unlocked())
	}
	if lock := offer(t, h, dev, secret); lock != LockNone {
		t.Fatalf("its own secret: %q", lock)
	}
	if !bytes.Equal(heldKey(h), key) {
		t.Fatal("unlocking gave a different key from the one that was made")
	}
}

func TestSomebodyElsesDeviceUnlocksNothing(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	ada, adaHome := addPerson(t, d, "Ada")
	grace, graceHome := addPerson(t, d, "Grace")
	secret := seal.NewKey()
	offer(t, adaHome, deviceOf(t, d, ada), secret)
	if _, err := adaHome.Offer(deviceOf(t, d, grace), secret, box.WrapPasskey); err == nil {
		t.Fatal("another person's device was given a copy of the key")
	}
	if graceHome.Unlocked() {
		t.Fatal("one person unlocking unlocked another")
	}
	if _, err := adaHome.Offer(deviceOf(t, d, ada), []byte("not the size of a secret"), box.WrapPasskey); err == nil {
		t.Fatal("a secret of the wrong size was taken")
	}
}

func TestOneDeviceUnlockingIsEnoughForTheRest(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	laptop, laptopSecret := deviceOf(t, d, id), seal.NewKey()
	offer(t, h, laptop, laptopSecret)
	key := heldKey(h)

	// A second device arrives while the key is open and is given a copy.
	phone, phoneSecret := anotherDevice(t, d, id, "phone"), seal.NewKey()
	if lock := offer(t, h, phone, phoneSecret); lock != LockNone {
		t.Fatalf("a device added while unlocked: %q", lock)
	}
	h.Lock()
	if lock := offer(t, h, phone, phoneSecret); lock != LockNone || !bytes.Equal(heldKey(h), key) {
		t.Fatalf("the second device alone: lock %q", lock)
	}

	// A third arrives with nobody unlocked. It has to wait for one of the
	// others, and then a touch gives it its own copy.
	h.Lock()
	tablet, tabletSecret := anotherDevice(t, d, id, "tablet"), seal.NewKey()
	if lockState(t, h, tablet) != LockOther || offer(t, h, tablet, tabletSecret) != LockOther {
		t.Fatal("a device with no copy of the key was let in")
	}
	offer(t, h, laptop, laptopSecret)
	if lockState(t, h, tablet) != LockNone {
		t.Fatal("the key is open and a device of its person is locked")
	}
	if lock := offer(t, h, tablet, nil); lock != LockNone {
		t.Fatalf("a touch with no secret while unlocked: %q", lock)
	}
	h.Lock()
	if lockState(t, h, tablet) != LockOther {
		t.Fatal("a touch with no secret was given a copy of the key")
	}
	offer(t, h, laptop, laptopSecret)
	offer(t, h, tablet, tabletSecret)
	h.Lock()
	if lock := offer(t, h, tablet, tabletSecret); lock != LockNone {
		t.Fatalf("the third device alone: %q", lock)
	}
}

// A browser that lost the key it kept gives a secret that opens nothing.
// With its person unlocked anywhere, its next touch sets it going again
// under the new one.
func TestABrowserThatLostItsKeyIsSetGoingAgain(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	laptop, laptopSecret := deviceOf(t, d, id), seal.NewKey()
	offer(t, h, laptop, laptopSecret)
	phone, old := anotherDevice(t, d, id, "phone"), seal.NewKey()
	kept := func(secret []byte) string {
		t.Helper()
		lock, err := h.Offer(phone, secret, box.WrapDevice)
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	kept(old)
	h.Lock()

	fresh := seal.NewKey()
	if lock := kept(fresh); lock != LockOther {
		t.Fatalf("a changed secret with nobody unlocked: %q", lock)
	}
	offer(t, h, laptop, laptopSecret)
	kept(fresh)
	h.Lock()
	if lock := kept(fresh); lock != LockNone {
		t.Fatalf("the new secret: %q", lock)
	}
	wraps, err := d.Box.KeyWraps(id)
	if err != nil || wraps[phone.ID].Passkey || wraps[phone.ID].Browsers != 2 || !wraps[laptop.ID].Passkey {
		t.Fatalf("wraps = %v, %v", wraps, err)
	}
}

// One passkey is used from more than one browser: a security key carried
// between them. One passes the passkey's secret on and one does not, and
// keeps a key of its own. Neither takes the other's way in, in whichever
// order they come.
func TestOnePasskeyInTwoBrowsers(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	key, passkeySecret := deviceOf(t, d, id), seal.NewKey()
	other := func(secret []byte) string {
		t.Helper()
		lock, err := h.Offer(key, secret, box.WrapDevice)
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	offer(t, h, key, passkeySecret)

	// The second browser gets no secret from the same passkey.
	phoneSecret := seal.NewKey()
	if lock := other(phoneSecret); lock != LockNone {
		t.Fatalf("the second browser while its person is unlocked: %q", lock)
	}
	h.Lock()
	if lock := offer(t, h, key, passkeySecret); lock != LockNone {
		t.Fatalf("the passkey's secret after another browser was used: %q", lock)
	}
	h.Lock()
	if lock := other(phoneSecret); lock != LockNone {
		t.Fatalf("the second browser alone: %q", lock)
	}

	// A third, borrowed, and the second having lost its key.
	borrowed := seal.NewKey()
	other(borrowed)
	h.Lock()
	if lock := other(seal.NewKey()); lock != LockOther {
		t.Fatalf("a browser with a key the box has never seen: %q", lock)
	}
	for name, try := range map[string]func() string{
		"the passkey's secret": func() string { return offer(t, h, key, passkeySecret) },
		"the second browser":   func() string { return other(phoneSecret) },
		"the borrowed browser": func() string { return other(borrowed) },
	} {
		h.Lock()
		if lock := try(); lock != LockNone {
			t.Fatalf("%s: %q", name, lock)
		}
	}
	// A secret opens only copies of its own kind.
	h.Lock()
	if lock := offer(t, h, key, phoneSecret); lock != LockOther {
		t.Fatalf("a browser's secret offered as the passkey's: %q", lock)
	}
	wraps, err := d.Box.KeyWraps(id)
	if err != nil || wraps[key.ID] != (box.Unlocks{Passkey: true, Browsers: 2}) {
		t.Fatalf("wraps = %v, %v", wraps, err)
	}
}

func TestTheKeyIsDroppedTwelveHoursAfterItsPersonLastAsked(t *testing.T) {
	clock := &handClock{now: time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)}
	d, err := New(Options{DataDir: t.TempDir(), Client: &llmtest.Fake{}, Registry: registry(), Log: quiet(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	id, h := addPerson(t, d, "Ada")
	offer(t, h, deviceOf(t, d, id), seal.NewKey())

	clock.pass(KeyIdle - time.Minute)
	if !h.Asking() {
		t.Fatal("the key was dropped before the limit")
	}
	// That was a request, so the limit runs from it.
	clock.pass(KeyIdle - time.Minute)
	if !h.Unlocked() {
		t.Fatal("a request did not push the limit back")
	}
	// Looking is not asking.
	clock.pass(time.Minute)
	if h.Unlocked() || h.Asking() || heldKey(h) != nil {
		t.Fatal("the key outlived twelve hours with nothing asked")
	}
}

// Asking holds the key for a week and no longer. A passkey's touch, with a
// secret or without, starts the week again.
func TestTheKeyIsDroppedAWeekAfterThePasskeyWasLastTouched(t *testing.T) {
	clock := &handClock{now: time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)}
	d, err := New(Options{DataDir: t.TempDir(), Client: &llmtest.Fake{}, Registry: registry(), Log: quiet(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	id, h := addPerson(t, d, "Ada")
	dev, secret := deviceOf(t, d, id), seal.NewKey()
	for name, touch := range map[string][]byte{"with a secret": secret, "with none": nil} {
		offer(t, h, dev, secret)
		asks := func(d time.Duration) {
			t.Helper()
			for range d / (6 * time.Hour) {
				clock.pass(6 * time.Hour)
				if !h.Asking() {
					t.Fatalf("%s: the key was dropped while its person was asking", name)
				}
			}
		}
		asks(KeyLongest - 6*time.Hour)
		if lock := offer(t, h, dev, touch); lock != LockNone {
			t.Fatalf("%s: a touch left it locked: %q", name, lock)
		}
		asks(KeyLongest - 6*time.Hour)
		clock.pass(6 * time.Hour)
		if h.Asking() || heldKey(h) != nil {
			t.Fatalf("%s: the key outlived a week with no passkey touched", name)
		}
	}
}

// What opens a person's conversations is in memory and nowhere else: not
// the data key, not the private half of the pair, not a device's secret.
// A restart therefore locks everybody, and the same secret opens the same
// key afterwards.
func TestNoKeyIsOnDisk(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir, &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	dev, secret := deviceOf(t, d, id), seal.NewKey()
	offer(t, h, dev, secret)
	key := heldKey(h)
	h.keyMu.Lock()
	priv := h.priv.Bytes()
	h.keyMu.Unlock()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	found := 0
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found++
		for what, secret := range map[string][]byte{"the data key": key, "the private key": priv, "a device's secret": secret} {
			if bytes.Contains(raw, secret) {
				t.Errorf("%s is in %s", what, filepath.Base(path))
			}
		}
		return nil
	})
	if err != nil || found == 0 {
		t.Fatalf("read %d files: %v", found, err)
	}

	again := open(t, dir, &llmtest.Fake{})
	h2, err := again.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if h2.Unlocked() || lockState(t, h2, dev) != LockTouch {
		t.Fatal("a restart left somebody unlocked")
	}
	if lock := offer(t, h2, dev, secret); lock != LockNone || !bytes.Equal(heldKey(h2), key) {
		t.Fatalf("after a restart: lock %q", lock)
	}
}

// A key just made is not yet settled, since something may still be landing
// in the clear from before it. The next unlock settles it, and that is kept
// in how the private half is sealed, which nothing on the disk can forge.
func TestTheSecondUnlockSettlesWhatIsSealed(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	dev := deviceOf(t, d, id)
	secret := seal.NewKey()
	offer(t, h, dev, secret)
	made, err := d.Box.PersonKeys(id)
	if err != nil {
		t.Fatal(err)
	}
	persona, err := h.Store.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := h.Store.NewConversation(persona.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Still read as it is: the key was made a moment ago.
	if _, err := h.Store.AppendMessage(c.ID, person.Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}

	h.Lock()
	if lock := offer(t, h, dev, secret); lock != LockNone {
		t.Fatalf("the second unlock: %q", lock)
	}
	settled, err := d.Box.PersonKeys(id)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(made.PrivateSealed, settled.PrivateSealed) {
		t.Fatal("the private half was not sealed again to say everything is sealed")
	}
	if _, err := seal.Open(heldKey(h), settled.PrivateSealed, settledBound(id)); err != nil {
		t.Fatalf("it does not open as settled: %v", err)
	}

	// It holds across locking, and across the box coming back up.
	h.Lock()
	if lock := offer(t, h, dev, secret); lock != LockNone {
		t.Fatalf("a third unlock: %q", lock)
	}
	again, _ := d.Box.PersonKeys(id)
	if !bytes.Equal(again.PrivateSealed, settled.PrivateSealed) {
		t.Error("a settled key was sealed yet again")
	}
	if _, err := h.Store.AppendMessage(c.ID, person.Message{Role: "assistant", Content: "hello to you"}); err != nil {
		t.Fatal(err)
	}
	if msgs, err := h.Store.Messages(c.ID); err != nil || len(msgs) != 2 {
		t.Fatalf("what was said reads back as %v, %v", msgs, err)
	}
}

// The public half beside a person's key is what a run is sealed to while
// they are away, and it sits in the clear. One that is not theirs is put
// right when they unlock.
func TestAPublicHalfThatIsNotTheirsIsPutRight(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	dev := deviceOf(t, d, id)
	secret := seal.NewKey()
	offer(t, h, dev, secret)
	own, err := d.Box.PersonKeys(id)
	if err != nil {
		t.Fatal(err)
	}
	h.Lock()
	if err := d.Box.SetPublicKey(id, seal.NewPair().PublicKey().Bytes()); err != nil {
		t.Fatal(err)
	}
	if lock := offer(t, h, dev, secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	got, err := d.Box.PersonKeys(id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.PublicKey, own.PublicKey) {
		t.Error("somebody else's public half was left beside the key")
	}
}
