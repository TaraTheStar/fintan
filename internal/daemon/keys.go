// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/seal"
)

// A person's conversations are sealed with a data key the box never writes
// down. A device gives the box a secret with a passkey ceremony; the secret
// opens that device's wrapped copy of the data key; and the box holds the
// key in this person's Home, in memory, for as long as they go on using it.
//
// There is one key per person, so one device unlocking is enough for the
// rest, and a device limited to some personas holds the same key as any
// other: what it reaches stays the box's to enforce.

// KeyIdle is how long the data key is held after its person last asked the
// box for anything. A session lasts far longer, so a session alone stops
// being enough to read: past this, reading takes a touch.
const KeyIdle = 12 * time.Hour

// KeyLongest is how long the data key is held with no passkey touched,
// whatever is asked for. A session taken from somebody's browser can ask for
// something every hour; it cannot touch their passkey.
const KeyLongest = 7 * 24 * time.Hour

// keyCheckEvery is how often a Home looks at whether its key has sat idle,
// so that the key leaves memory at the limit and not at the next request.
const keyCheckEvery = time.Minute

// Why a signed-in device is locked.
const (
	LockNone = ""
	// LockNew: its person has no key yet. The first touch that carries a
	// secret makes one.
	LockNew = "new"
	// LockTouch: the box holds a copy of the key for this device, and a
	// touch should open it.
	LockTouch = "touch"
	// LockOther: nothing this device has given opens the key. Another of
	// its person's devices has to unlock; a touch here then gives this one
	// a copy of its own.
	LockOther = "other"
)

// SecretSize is the size of what a device gives: the PRF extension's
// output, or the output of a key the device keeps, both one SHA-256 wide.
const SecretSize = 32

func wrapBound(person, device string) string { return "wrap|" + person + "|" + device }

func privateBound(person string) string { return "private|" + person }

// settledBound is what the private half is sealed to once everything its
// person said before they had a key has been sealed (person.Store.Settle).
// It is the one record of that the disk cannot forge: only the data key
// seals to it, so a private half that opens this way was sealed by this
// person's box after it had finished, and one put back the old way needs a
// copy of the disk from before.
func settledBound(person string) string { return "private|" + person + "|settled" }

// retiredBound is what the private half of a pair that has been replaced is
// sealed to while it is kept (renewPairLocked).
func retiredBound(person string) string { return "private|" + person + "|retired" }

// expireLocked drops the key if its person has not asked for anything in
// KeyIdle, or touched a passkey in KeyLongest. The caller holds keyMu.
func (h *Home) expireLocked() {
	now := h.daemon.opts.Clock.Now()
	if h.data != nil && (now.Sub(h.asked) >= KeyIdle || now.Sub(h.touched) >= KeyLongest) {
		h.lockLocked()
	}
}

// lockLocked drops the key, and with it everything the box held in the
// clear because it had the key: the store's copy and its search index, the
// conversations kept in memory for the model, the pictures not sent yet,
// and the last answers kept for a page that reconnects. An answer being
// written is stopped, since it has nowhere to be written to. The caller
// holds keyMu.
func (h *Home) lockLocked() {
	if h.data == nil {
		return
	}
	clear(h.data)
	h.data, h.priv = nil, nil
	h.Store.Lock()
	h.held.drop(func(heldPicture) bool { return true })
	// A run of a task is left to finish: it works with nobody there, under
	// a key of its own.
	h.mu.Lock()
	for _, stop := range h.busy {
		stop()
	}
	working := make([]string, 0, len(h.runs))
	for id := range h.runs {
		working = append(working, id)
	}
	h.mu.Unlock()
	h.Live.ForgetAllBut(working)
	h.Bus.ForgetAll()
}

// holdLocked takes a key that has just been opened. The caller holds keyMu.
//
// opened says how the private half was found sealed, and so whether what
// this person said before they had a key is known to be sealed already.
// retired is the private half of a pair this one replaced, if what was
// sealed to it may not all have been sealed again yet.
func (h *Home) holdLocked(data []byte, priv, retired *seal.PrivateKey, opened privateState) {
	priv, retired = h.renewPairLocked(data, priv, retired, opened)
	h.data, h.priv = data, priv
	h.asked = h.daemon.opts.Clock.Now()
	h.touched = h.asked
	h.Store.Unlock(data, priv)
	if retired != nil {
		h.resealLocked(retired)
	}
	if opened == privateSettled {
		h.Store.Settle()
		if remains, err := h.Store.ClearRemains(); err == nil && remains {
			h.daemon.log.Error("something of a person's is on disk in the clear after all of it was sealed; it was not written by this box and is refused where it is read", "person", h.person)
		}
		return
	}
	// What this person said before they had a key is sealed now that there
	// is one. A failure leaves that text as readable as it was, and the
	// next unlock tries again; it is no reason to keep its person out.
	n, err := h.Store.SealInPlace()
	if err != nil {
		h.daemon.log.Error("cannot seal what a person said before they had a key", "person", h.person, "err", err)
		return
	}
	if n > 0 {
		h.daemon.log.Info("sealed what a person said before they had a key", "person", h.person, "values", n)
	}
	// A key made this moment is not settled yet. Something of its person's
	// may be half written in the clear by whatever began before there was
	// a key, a run of a task for one, and lands after the sealing. The next
	// unlock seals that and settles.
	if opened == privateMade {
		return
	}
	sealed, err := seal.Seal(data, priv.Bytes(), settledBound(h.person))
	if err == nil {
		err = h.daemon.Box.SetPrivateSealed(h.person, sealed)
	}
	if err != nil {
		h.daemon.log.Error("cannot record that everything a person said is sealed", "person", h.person, "err", err)
		return
	}
	h.Store.Settle()
}

// renewPairLocked replaces a person's key pair of X25519 alone with one that
// has ML-KEM beside it, and returns the pair to hold and the old private
// half to seal everything again from. It is done at an unlock because that
// is the only time the box has the data key to seal the new private half
// under. A failure leaves the old pair in use, and the next unlock tries
// again. The caller holds keyMu.
func (h *Home) renewPairLocked(data []byte, priv, retired *seal.PrivateKey, opened privateState) (*seal.PrivateKey, *seal.PrivateKey) {
	if priv.Version() >= 2 {
		return priv, retired
	}
	// The new half is sealed the way the old one was found, so that
	// whether its person has settled is carried over and not forged.
	bound := privateBound(h.person)
	if opened == privateSettled {
		bound = settledBound(h.person)
	}
	next := seal.NewPair()
	privSealed, err := seal.Seal(data, next.Bytes(), bound)
	if err != nil {
		h.daemon.log.Error("cannot renew a person's key pair", "person", h.person, "err", err)
		return priv, retired
	}
	retiredSealed, err := seal.Seal(data, priv.Bytes(), retiredBound(h.person))
	if err != nil {
		h.daemon.log.Error("cannot renew a person's key pair", "person", h.person, "err", err)
		return priv, retired
	}
	if err := h.daemon.Box.RenewKeyPair(h.person, next.PublicKey().Bytes(), privSealed, retiredSealed); err != nil {
		h.daemon.log.Error("cannot renew a person's key pair", "person", h.person, "err", err)
		return priv, retired
	}
	h.daemon.log.Info("renewed a person's key pair with ML-KEM-768 beside X25519", "person", h.person)
	return next, priv
}

// resealLocked seals again to the current pair what was sealed to retired,
// and forgets retired once nothing needs it. A failure keeps it, sealed,
// for the next unlock to finish with. The caller holds keyMu.
func (h *Home) resealLocked(retired *seal.PrivateKey) {
	n, err := h.Store.Reseal(retired)
	if err != nil {
		h.daemon.log.Error("cannot seal again what was sealed to a person's old key pair", "person", h.person, "err", err)
		return
	}
	if err := h.daemon.Box.ForgetRetiredKey(h.person); err != nil {
		h.daemon.log.Error("cannot forget a person's old key pair", "person", h.person, "err", err)
		return
	}
	h.daemon.log.Info("sealed again to a person's new key pair", "person", h.person, "values", n)
}

// privateState is how a person's private half was found when their key was
// opened.
type privateState int

const (
	privateUnsettled privateState = iota // sealed before everything in the clear was
	privateSettled                       // sealed after (settledBound)
	privateMade                          // made this moment, with the key
)

// Asking records that this person's device has asked the box for something,
// and reports whether the key is held. It is the one place the idle limit
// is pushed back, so only a request from a session that can already read
// keeps the key in memory.
func (h *Home) Asking() bool {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()
	if h.data == nil {
		return false
	}
	h.asked = h.daemon.opts.Clock.Now()
	return true
}

// Unlocked reports whether the key is held, without counting as a request.
func (h *Home) Unlocked() bool {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()
	return h.data != nil
}

// Lock drops the key: its person signed out of their last session.
func (h *Home) Lock() {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.lockLocked()
}

// LockState says whether a device of this person is locked, and why.
func (h *Home) LockState(dev box.Device) (string, error) {
	if dev.Recovering {
		return LockOther, nil
	}
	if h.Unlocked() {
		return LockNone, nil
	}
	if _, err := h.daemon.Box.PersonKeys(h.person); errors.Is(err, box.ErrNotFound) {
		return LockNew, nil
	} else if err != nil {
		return "", err
	}
	if has, err := h.daemon.Box.HasKeyWrap(dev.ID); err != nil {
		return "", err
	} else if !has {
		return LockOther, nil
	}
	return LockTouch, nil
}

// Offer takes the secret a device gave with a passkey ceremony the caller
// has verified, and reports whether the device is still locked and why.
// secret may be empty: a device that gave none can still read while
// another of its person's devices holds the key open.
//
// from says where the secret came from, box.WrapPasskey or box.WrapDevice.
//
// The secret is used here and not kept. It is never written, logged or put
// in an error.
func (h *Home) Offer(dev box.Device, secret []byte, from string) (string, error) {
	if dev.Person != h.person {
		return "", errors.New("that device is somebody else's")
	}
	if len(secret) != 0 && len(secret) != SecretSize {
		return "", errors.New("that is not a secret a device gives")
	}
	// A device that came by a recover link was put here by the operator.
	// It is given no copy of the key because another device has it open,
	// and opens nothing by being signed in beside one that does: it has to
	// open the key itself first (OpenWithRecoveryKey, StartAgain).
	if dev.Recovering {
		return LockOther, nil
	}
	st := h.daemon.Box
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()

	keys, err := st.PersonKeys(h.person)
	if errors.Is(err, box.ErrNotFound) {
		if len(secret) == 0 {
			return LockNew, nil
		}
		return LockNone, h.makeKeysLocked(dev, secret, from)
	}
	if err != nil {
		return "", err
	}

	if len(secret) != 0 {
		// A passkey has one copy under its own secret and one for each
		// browser that keeps a key instead, so the secret is tried against
		// every copy of its kind.
		wraps, err := st.DeviceKeyWraps(dev.ID, from)
		if err != nil {
			return "", err
		}
		for _, wrap := range wraps {
			data, err := seal.Unwrap(secret, wrap.Wrapped, wrapBound(h.person, dev.ID))
			if err != nil {
				continue
			}
			priv, retired, opened, err := h.openPrivate(data, keys)
			if err != nil {
				return "", err
			}
			if err := st.KeyWrapUsed(wrap.ID); err != nil {
				return "", err
			}
			h.holdLocked(data, priv, retired, opened)
			return LockNone, nil
		}
	}
	if h.data == nil {
		// Nothing this device gave opens the key, and nobody else has it
		// open.
		return LockOther, nil
	}
	// The key is open, by another device or by this one earlier, and this
	// is a device of the same person whose passkey has just been verified.
	// It is given a copy of its own, so that it can unlock by itself next
	// time. The same is how a browser that lost its key is set going
	// again, and how a passkey carried to another browser comes to open
	// the key there: that copy is added beside the others and replaces
	// none of them.
	if len(secret) != 0 {
		wrapped, err := seal.Wrap(secret, h.data, wrapBound(h.person, dev.ID))
		if err != nil {
			return "", err
		}
		if err := st.SetKeyWrap(box.KeyWrap{Device: dev.ID, Kind: from, Wrapped: wrapped}); err != nil {
			return "", err
		}
	}
	h.asked = h.daemon.opts.Clock.Now()
	h.touched = h.asked
	return LockNone, nil
}

// ForgetKept forgets the copy that a key one browser kept opens. That
// browser's passkey has begun giving a secret there and its own key is
// being thrown away, so the copy would open for nothing again.
func (h *Home) ForgetKept(dev box.Device, secret []byte) error {
	if dev.Person != h.person || len(secret) != SecretSize {
		return nil
	}
	wraps, err := h.daemon.Box.DeviceKeyWraps(dev.ID, box.WrapDevice)
	if err != nil {
		return err
	}
	for _, wrap := range wraps {
		if _, err := seal.Unwrap(secret, wrap.Wrapped, wrapBound(h.person, dev.ID)); err == nil {
			return h.daemon.Box.DeleteKeyWrap(wrap.ID)
		}
	}
	return nil
}

// makeKeysLocked makes a person's data key and key pair, files the first
// wrapped copy, and holds the key. The caller holds keyMu.
func (h *Home) makeKeysLocked(dev box.Device, secret []byte, from string) error {
	data, pair := seal.NewKey(), seal.NewPair()
	wrapped, err := seal.Wrap(secret, data, wrapBound(h.person, dev.ID))
	if err != nil {
		return err
	}
	privSealed, err := seal.Seal(data, pair.Bytes(), privateBound(h.person))
	if err != nil {
		return err
	}
	created, err := h.daemon.Box.CreatePersonKeys(
		box.PersonKeys{Person: h.person, PublicKey: pair.PublicKey().Bytes(), PrivateSealed: privSealed},
		box.KeyWrap{Device: dev.ID, Kind: from, Wrapped: wrapped})
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("person %s already has keys", h.person)
	}
	h.holdLocked(data, pair, nil, privateMade)
	return nil
}

// openPrivate opens the private half of a person's key pair and says how it
// was sealed. It opens too the private half of the pair this one replaced,
// if that has been kept because something sealed to it may not have been
// sealed again yet.
//
// The public half beside it is kept in the clear, and it is what a run of a
// task is sealed to while its person is away. Nothing but this vouches for
// it: put another there and every run from then on opens for whoever holds
// its private half and not for the person. So the two are compared, and a
// public half that is not this key's is replaced by the one that is.
func (h *Home) openPrivate(data []byte, keys box.PersonKeys) (priv, retired *seal.PrivateKey, state privateState, err error) {
	state = privateSettled
	raw, err := seal.Open(data, keys.PrivateSealed, settledBound(keys.Person))
	if err != nil {
		state = privateUnsettled
		raw, err = seal.Open(data, keys.PrivateSealed, privateBound(keys.Person))
	}
	if err != nil {
		return nil, nil, 0, fmt.Errorf("the key pair does not open with its data key: %w", err)
	}
	if priv, err = seal.ParsePrivate(raw); err != nil {
		return nil, nil, 0, err
	}
	if len(keys.RetiredSealed) != 0 {
		raw, err := seal.Open(data, keys.RetiredSealed, retiredBound(keys.Person))
		if err == nil {
			retired, err = seal.ParsePrivate(raw)
		}
		if err != nil {
			return nil, nil, 0, fmt.Errorf("the old key pair does not open with its data key: %w", err)
		}
	}
	if public := priv.PublicKey().Bytes(); !bytes.Equal(public, keys.PublicKey) {
		h.daemon.log.Error("the public half of a person's key was not their own and has been put right; runs of their tasks sealed to the other one will not open", "person", keys.Person)
		if err := h.daemon.Box.SetPublicKey(keys.Person, public); err != nil {
			return nil, nil, 0, err
		}
	}
	return priv, retired, state, nil
}

// SessionEnded is called when one of this person's sessions has ended, by
// signing out or by its device being removed. The pictures that device had
// picked and not sent go with it. The key is dropped with the last of them:
// nobody is signed in to read with it.
func (h *Home) SessionEnded(device string) {
	h.held.drop(func(p heldPicture) bool { return p.device == device })
	n, err := h.daemon.Box.CountSessions(h.person)
	if err != nil {
		h.daemon.log.Error("cannot count a person's sessions; dropping their key", "err", err)
		n = 0
	}
	if n == 0 {
		h.Lock()
	}
}

// keyLoop drops the key once it has sat idle, and the pictures nobody sent.
func (h *Home) keyLoop(ctx context.Context) {
	defer h.loops.Done()
	for h.daemon.opts.Clock.Sleep(ctx, keyCheckEvery) == nil {
		h.Unlocked()
		h.expirePictures()
	}
}

// ---- getting back in ----

func recoveryBound(person string) string { return "recovery|" + person }

// ErrLocked is returned by what needs the key open. It is the store's own
// error, so a caller checks for one thing whichever of them refused.
var ErrLocked = person.ErrLocked

// Recovery reports what this person chose to get back in with, and whether
// a recovery key has been made and is waiting to be typed back. A person
// with no key yet has chosen nothing.
func (h *Home) Recovery() (choice string, pending bool, err error) {
	keys, err := h.daemon.Box.PersonKeys(h.person)
	if errors.Is(err, box.ErrNotFound) {
		return box.RecoveryUnset, false, nil
	}
	if err != nil {
		return "", false, err
	}
	return keys.Recovery, len(keys.RecoveryPending) != 0, nil
}

// NewRecoveryKey makes a recovery key and returns its words, which are
// shown to its person once and kept nowhere. It opens nothing until they
// have typed it back (ConfirmRecoveryKey).
func (h *Home) NewRecoveryKey() (string, error) {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()
	if h.data == nil {
		return "", ErrLocked
	}
	words := seal.NewRecoveryKey()
	secret, err := seal.ParseRecoveryKey(words)
	if err != nil {
		return "", err
	}
	wrapped, err := seal.Wrap(secret, h.data, recoveryBound(h.person))
	if err != nil {
		return "", err
	}
	if err := h.daemon.Box.SetRecoveryPending(h.person, wrapped); err != nil {
		return "", err
	}
	return words, nil
}

// ErrNotTheKey is returned for a recovery key that does not open what it
// was typed for.
var ErrNotTheKey = errors.New("that is not the recovery key")

// ConfirmRecoveryKey puts a recovery key into use once its person has typed
// it back, which shows that what they wrote down is what was made.
func (h *Home) ConfirmRecoveryKey(typed string) error {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()
	if h.data == nil {
		return ErrLocked
	}
	keys, err := h.daemon.Box.PersonKeys(h.person)
	if err != nil {
		return err
	}
	secret, err := seal.ParseRecoveryKey(typed)
	if err != nil || len(keys.RecoveryPending) == 0 {
		return ErrNotTheKey
	}
	if _, err := seal.Unwrap(secret, keys.RecoveryPending, recoveryBound(h.person)); err != nil {
		return ErrNotTheKey
	}
	return h.daemon.Box.ConfirmRecovery(h.person)
}

// ChooseRecovery records a choice that is not a recovery key: a second
// passkey, or nothing. Any recovery key there was stops working.
func (h *Home) ChooseRecovery(choice string) error {
	return h.daemon.Box.ChooseRecovery(h.person, choice)
}

// OpenWithRecoveryKey opens the key with the recovery key its person wrote
// down. It is for a person back on a new device after losing the others,
// and the caller has verified that device's passkey. A device that came by
// a recover link has from here shown that it is its person's.
func (h *Home) OpenWithRecoveryKey(dev box.Device, typed string) error {
	if dev.Person != h.person {
		return errors.New("that device is somebody else's")
	}
	// The keys are read under the lock: opening them may replace the pair
	// (renewPairLocked), which two unlocks at once must not both do.
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	keys, err := h.daemon.Box.PersonKeys(h.person)
	if errors.Is(err, box.ErrNotFound) {
		return ErrNotTheKey
	}
	if err != nil {
		return err
	}
	secret, err := seal.ParseRecoveryKey(typed)
	if err != nil || len(keys.RecoveryWrapped) == 0 {
		return ErrNotTheKey
	}
	data, err := seal.Unwrap(secret, keys.RecoveryWrapped, recoveryBound(h.person))
	if err != nil {
		return ErrNotTheKey
	}
	priv, retired, opened, err := h.openPrivate(data, keys)
	if err != nil {
		return err
	}
	if err := h.daemon.Box.DeviceRecovered(dev.ID); err != nil {
		return err
	}
	h.holdLocked(data, priv, retired, opened)
	return nil
}

// ErrLimitedDevice and ErrHasRecoveryKey are why starting again is refused.
var (
	ErrLimitedDevice  = errors.New("a device limited to some personas cannot start again")
	ErrHasRecoveryKey = errors.New("a person who kept a recovery key cannot start again")
)

// StartAgain gives up on a key nothing can open: every conversation is
// deleted with its container, and every secret; the old key and its copies
// are thrown away, and a new key is made from the secret this device gave.
// Memory, "about me", reminders and tasks were never sealed and stay.
//
// It is for a person who lost every device and has no recovery key. It is
// refused while the key is open, when there is nothing to give up on; to a
// person who kept a recovery key, since that opens what this would delete;
// and to a device limited to some personas, which is limited because it may
// be lost.
func (h *Home) StartAgain(dev box.Device, secret []byte, from string) error {
	if dev.Person != h.person {
		return errors.New("that device is somebody else's")
	}
	if len(secret) != SecretSize {
		return errors.New("this device gave nothing to make a new key from")
	}
	had, err := h.startAgain(dev, secret, from)
	// Once the key is let go of, which what uses a container also asks for.
	var wg sync.WaitGroup
	for _, conversation := range had {
		wg.Go(func() { h.RemoveContainer(conversation) })
	}
	wg.Wait()
	return err
}

// startAgain is StartAgain but for the containers. It returns the
// conversations it deleted that had one.
func (h *Home) startAgain(dev box.Device, secret []byte, from string) (had []string, err error) {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	h.expireLocked()
	if h.data != nil {
		return nil, errors.New("the key is open; there is nothing to start again from")
	}
	// Read here, under the lock and from the box, and not taken from what
	// the caller held: both can change between asking and doing.
	now, err := h.daemon.Box.Device(dev.ID)
	if err != nil {
		return nil, err
	}
	if now.Narrowed {
		return nil, ErrLimitedDevice
	}
	if keys, err := h.daemon.Box.PersonKeys(h.person); err == nil && keys.Recovery == box.RecoveryKey {
		return nil, ErrHasRecoveryKey
	} else if err != nil && !errors.Is(err, box.ErrNotFound) {
		return nil, err
	}
	convs, err := h.Store.ConversationStates()
	if err != nil {
		return nil, err
	}
	if err := h.Store.DeleteSealed(); err != nil {
		return nil, err
	}
	for _, c := range convs {
		// A run's container goes when the run ends.
		if c.Task == 0 && !c.ContainerUsed.IsZero() {
			had = append(had, c.ID)
		}
	}
	h.Live.ForgetAll()
	if err := h.daemon.Box.DeletePersonKeys(h.person); err != nil {
		return had, err
	}
	if err := h.daemon.Box.DeviceRecovered(dev.ID); err != nil {
		return had, err
	}
	return had, h.makeKeysLocked(dev, secret, from)
}
