// SPDX-License-Identifier: AGPL-3.0-or-later

package box

import (
	"database/sql"
	"errors"
)

// PersonKeys is what the box keeps of a person's keys: the public half of
// their key pair, and the private half sealed under the data key. The data
// key itself is not here or anywhere else on disk.
type PersonKeys struct {
	Person        string
	PublicKey     []byte
	PrivateSealed []byte
	// Recovery is what the person chose to get back in with after losing
	// every device; see the Recovery constants.
	Recovery string
	// RecoveryWrapped is the data key wrapped under their recovery key, and
	// RecoveryPending one that has been shown and not yet typed back.
	RecoveryWrapped []byte
	RecoveryPending []byte
	// RetiredSealed is the private half of the pair this one replaced,
	// sealed under the data key, kept until everything sealed to it has
	// been sealed again to this one (RenewKeyPair).
	RetiredSealed []byte
}

// What a person chose to get back in with.
const (
	RecoveryUnset   = ""        // not chosen yet
	RecoveryPasskey = "passkey" // a second passkey
	RecoveryKey     = "key"     // a recovery key
	RecoveryNone    = "none"    // neither
)

// Where the secret that wraps a copy of the data key comes from.
const (
	WrapPasskey = "passkey" // the passkey's own secret
	WrapDevice  = "device"  // a key the device's browser keeps
)

// KeyWrap is one copy of a person's data key, wrapped under a secret that
// one of their devices gives. A device has at most one under its passkey's
// secret, and one for each browser that keeps a key of its own because the
// passkey gave it no secret there.
type KeyWrap struct {
	ID      int64
	Device  string
	Kind    string
	Wrapped []byte
}

// BrowsersKept is how many browsers' copies one passkey keeps. A passkey
// carried between borrowed machines leaves one behind in each; past this
// many, the one unused longest is forgotten.
const BrowsersKept = 8

// PersonKeys returns a person's keys, or ErrNotFound for a person who has
// none yet: one who joined before conversations were sealed and has not
// signed in since.
func (s *Store) PersonKeys(person string) (PersonKeys, error) {
	k := PersonKeys{Person: person}
	err := s.db.QueryRow(`SELECT public_key, private_sealed, recovery, recovery_wrapped, recovery_pending, retired_sealed FROM person_keys WHERE person = ?`, person).
		Scan(&k.PublicKey, &k.PrivateSealed, &k.Recovery, &k.RecoveryWrapped, &k.RecoveryPending, &k.RetiredSealed)
	if errors.Is(err, sql.ErrNoRows) {
		return PersonKeys{}, ErrNotFound
	}
	return k, err
}

// CreatePersonKeys files a person's keys with the first wrapped copy of
// their data key, in one commit: keys with no copy that opens them would be
// keys nobody could use. It reports false, and changes nothing, if the
// person already has keys.
func (s *Store) CreatePersonKeys(k PersonKeys, first KeyWrap) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO person_keys (person, public_key, private_sealed, created_at) VALUES (?, ?, ?, ?)`,
		k.Person, k.PublicKey, k.PrivateSealed, s.stamp())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := s.setKeyWrap(tx, first); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) setKeyWrap(q interface {
	Exec(string, ...any) (sql.Result, error)
}, w KeyWrap) error {
	now := s.stamp()
	if w.Kind == WrapPasskey {
		if _, err := q.Exec(`DELETE FROM key_wraps WHERE device = ? AND kind = ?`, w.Device, WrapPasskey); err != nil {
			return err
		}
	}
	if _, err := q.Exec(`INSERT INTO key_wraps (device, kind, wrapped, created_at, used_at) VALUES (?, ?, ?, ?, ?)`,
		w.Device, w.Kind, w.Wrapped, now, now); err != nil {
		return err
	}
	_, err := q.Exec(`DELETE FROM key_wraps WHERE device = ? AND kind = ? AND id NOT IN
		(SELECT id FROM key_wraps WHERE device = ? AND kind = ? ORDER BY used_at DESC, id DESC LIMIT ?)`,
		w.Device, WrapDevice, w.Device, WrapDevice, BrowsersKept)
	return err
}

// SetKeyWrap files a copy of the data key for a device. One under the
// passkey's secret replaces the one before it; one under a key a browser
// keeps is added beside the others, since each browser has its own.
func (s *Store) SetKeyWrap(w KeyWrap) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.setKeyWrap(tx, w); err != nil {
		return err
	}
	return tx.Commit()
}

// DeviceKeyWraps returns a device's copies of its person's data key of one
// kind, the one used last first.
func (s *Store) DeviceKeyWraps(device, kind string) ([]KeyWrap, error) {
	rows, err := s.db.Query(`SELECT id, wrapped FROM key_wraps WHERE device = ? AND kind = ? ORDER BY used_at DESC, id DESC`, device, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyWrap
	for rows.Next() {
		w := KeyWrap{Device: device, Kind: kind}
		if err := rows.Scan(&w.ID, &w.Wrapped); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// KeyWrapUsed notes that a copy has just opened the key.
func (s *Store) KeyWrapUsed(id int64) error {
	_, err := s.db.Exec(`UPDATE key_wraps SET used_at = ? WHERE id = ?`, s.stamp(), id)
	return err
}

// DeleteKeyWrap forgets one copy.
func (s *Store) DeleteKeyWrap(id int64) error {
	_, err := s.db.Exec(`DELETE FROM key_wraps WHERE id = ?`, id)
	return err
}

// HasKeyWrap reports whether a device holds any copy of the data key.
func (s *Store) HasKeyWrap(device string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM key_wraps WHERE device = ?`, device).Scan(&n)
	return n > 0, err
}

// Unlocks says how a device opens its person's conversations by itself.
type Unlocks struct {
	// Passkey: its passkey's secret opens them, in a browser that passes
	// the secret on.
	Passkey bool
	// Browsers is how many browsers keep a key of their own for it.
	Browsers int
}

// KeyWraps reports how each of a person's devices that holds a copy of the
// data key opens it, by device id.
func (s *Store) KeyWraps(person string) (map[string]Unlocks, error) {
	rows, err := s.db.Query(`SELECT w.device, w.kind FROM key_wraps w JOIN devices d ON d.id = w.device WHERE d.person = ?`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Unlocks{}
	for rows.Next() {
		var device, kind string
		if err := rows.Scan(&device, &kind); err != nil {
			return nil, err
		}
		u := out[device]
		if kind == WrapPasskey {
			u.Passkey = true
		} else {
			u.Browsers++
		}
		out[device] = u
	}
	return out, rows.Err()
}

// SetRecoveryPending files a recovery key that has been shown and not yet
// typed back, replacing any earlier one that was never confirmed. The key
// already in use, if there is one, goes on working until this one is.
func (s *Store) SetRecoveryPending(person string, wrapped []byte) error {
	return s.updateKeys(`UPDATE person_keys SET recovery_pending = ? WHERE person = ?`, wrapped, person)
}

// ConfirmRecovery puts the pending recovery key into use, in place of any
// before it.
func (s *Store) ConfirmRecovery(person string) error {
	return s.updateKeys(`UPDATE person_keys SET recovery = ?, recovery_wrapped = recovery_pending, recovery_pending = NULL
		WHERE person = ? AND recovery_pending IS NOT NULL`, RecoveryKey, person)
}

// ChooseRecovery records a choice that is not a recovery key, and with it
// throws away any recovery key there was: one that still opened everything
// after its person chose to have none would be a key they no longer know
// they have to guard.
func (s *Store) ChooseRecovery(person, choice string) error {
	if choice != RecoveryPasskey && choice != RecoveryNone {
		return errors.New("that is not a way back in")
	}
	return s.updateKeys(`UPDATE person_keys SET recovery = ?, recovery_wrapped = NULL, recovery_pending = NULL WHERE person = ?`, choice, person)
}

// SetPrivateSealed replaces the sealed private half of a person's key pair
// with the same half sealed again.
func (s *Store) SetPrivateSealed(person string, sealed []byte) error {
	return s.updateKeys(`UPDATE person_keys SET private_sealed = ? WHERE person = ?`, sealed, person)
}

// SetPublicKey replaces the public half kept beside a person's key pair. It
// is for the caller that has just opened the private half and found the two
// do not match.
func (s *Store) SetPublicKey(person string, public []byte) error {
	return s.updateKeys(`UPDATE person_keys SET public_key = ? WHERE person = ?`, public, person)
}

// RenewKeyPair puts a new key pair in place of a person's old one, keeping
// the old private half (sealed) beside it until ForgetRetiredKey. The three
// are written together: a new public key with no record of the old private
// half would leave whatever was sealed to the old one unopenable.
func (s *Store) RenewKeyPair(person string, public, privateSealed, retiredSealed []byte) error {
	return s.updateKeys(`UPDATE person_keys SET public_key = ?, private_sealed = ?, retired_sealed = ? WHERE person = ?`,
		public, privateSealed, retiredSealed, person)
}

// ForgetRetiredKey throws away the private half a person's key pair
// replaced, once nothing sealed to it is left. The bytes are written over,
// not only unlinked.
func (s *Store) ForgetRetiredKey(person string) error {
	if _, err := s.db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return err
	}
	return s.updateKeys(`UPDATE person_keys SET retired_sealed = NULL WHERE person = ?`, person)
}

func (s *Store) updateKeys(query string, args ...any) error {
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePersonKeys throws away a person's keys and every copy of them.
// Whatever was sealed with them cannot be opened again.
func (s *Store) DeletePersonKeys(person string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM key_wraps WHERE device IN (SELECT id FROM devices WHERE person = ?)`, person); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM person_keys WHERE person = ?`, person); err != nil {
		return err
	}
	return tx.Commit()
}

// CountSessions reports how many sessions a person's devices hold that have
// not expired.
func (s *Store) CountSessions(person string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM sessions s JOIN devices d ON d.id = s.device WHERE d.person = ? AND s.expires_at > ?`,
		person, s.stamp()).Scan(&n)
	return n, err
}
