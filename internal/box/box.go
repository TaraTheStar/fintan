// SPDX-License-Identifier: AGPL-3.0-or-later

// Package box is the box-level store: the people on this box, the devices
// that are theirs, the sessions those devices hold and the one-time links by
// which a person or a device arrives.
//
// It holds no content. What a person says, remembers and is reminded of lives
// in that person's own directory (package person), so opening this database
// is not a way to read anybody.
package box

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	azstore "github.com/TaraTheStar/azoth/store"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store wraps the box database. Safe for concurrent use.
type Store struct {
	db *sql.DB
	// now is the clock, replaceable in tests so expiry can be exercised
	// without sleeping.
	now func() time.Time
}

// Open opens (creating if needed) the box database at path.
func Open(path string) (*Store, error) {
	db, err := azstore.Open(path)
	if err != nil {
		return nil, err
	}
	if err := azstore.Migrate(db, migrationFS, "migrations"); err != nil {
		db.Close()
		return nil, err
	}
	// One connection: every write here is small, and a single writer means two
	// people arriving at once queue instead of one of them failing on a lock.
	db.SetMaxOpenConns(1)
	return &Store{db: db, now: time.Now}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// SetClock replaces the clock. For tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339) }

func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339, v)
	return t
}

// ErrNotFound is returned when the named row does not exist.
var ErrNotFound = errors.New("not found")

// NewID returns a random identifier, short enough to read in a path and long
// enough that guessing one is not a strategy. It is not a secret: an id names
// a row, and what may be done to the row is decided by who is asking.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("box: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// NewToken returns a bearer secret for a session cookie or a one-time link.
func NewToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("box: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// hashToken is how a bearer secret is stored. A plain SHA-256 is enough
// because the input is 256 random bits, which there is nothing to brute-force.
func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// ---- people ----

// Person is someone on the box.
type Person struct {
	ID        string
	Name      string
	Operator  bool
	CreatedAt time.Time
}

// MaxNameLen bounds every name a person types: their own, a persona's, a
// device's.
const MaxNameLen = 64

// CleanName trims a typed name and refuses one that is empty, too long or
// carries a control character. Names are shown back in pages and prompts, so
// a newline in one is a way to forge a line of either.
func CleanName(what, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%s is empty", what)
	}
	if len(name) > MaxNameLen {
		return "", fmt.Errorf("%s is longer than %d bytes", what, MaxNameLen)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%s contains a control character", what)
		}
	}
	return name, nil
}

// Person returns one person by id.
func (s *Store) Person(id string) (Person, error) {
	var p Person
	var created string
	err := s.db.QueryRow(`SELECT id, name, operator, created_at FROM people WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Operator, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, ErrNotFound
	}
	if err != nil {
		return Person{}, err
	}
	p.CreatedAt = parseTime(created)
	return p, nil
}

// People lists everyone on the box, in the order they joined.
func (s *Store) People() ([]Person, error) {
	rows, err := s.db.Query(`SELECT id, name, operator, created_at FROM people ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Person
	for rows.Next() {
		var p Person
		var created string
		if err := rows.Scan(&p.ID, &p.Name, &p.Operator, &created); err != nil {
			return nil, err
		}
		p.CreatedAt = parseTime(created)
		out = append(out, p)
	}
	return out, rows.Err()
}

// CountPeople reports how many people are on the box. Zero is the fresh box,
// the only state in which a setup link is honoured.
func (s *Store) CountPeople() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM people`).Scan(&n)
	return n, err
}

// ---- models ----

// OfferModel lets a person use a restricted model.
func (s *Store) OfferModel(person, model string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO model_offers (person, model) VALUES (?, ?)`, person, model)
	return err
}

// WithdrawModel takes a restricted model back from a person.
func (s *Store) WithdrawModel(person, model string) error {
	_, err := s.db.Exec(`DELETE FROM model_offers WHERE person = ? AND model = ?`, person, model)
	return err
}

// ModelOffers lists the restricted models each person has been offered, by
// person id.
func (s *Store) ModelOffers() (map[string][]string, error) {
	rows, err := s.db.Query(`SELECT person, model FROM model_offers ORDER BY person, model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var person, model string
		if err := rows.Scan(&person, &model); err != nil {
			return nil, err
		}
		out[person] = append(out[person], model)
	}
	return out, rows.Err()
}

// ModelOffered reports whether a person has been offered a restricted model.
func (s *Store) ModelOffered(person, model string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM model_offers WHERE person = ? AND model = ?`, person, model).Scan(&n)
	return n > 0, err
}

// ---- containers ----

// ErrNoRange is returned when every range of users the account can hand out
// already belongs to somebody.
var ErrNoRange = errors.New("every range of users this box can give out is taken")

// GiveCells lets a person run code in containers and reports which range of
// host users theirs are mapped to. ranges is how many the account has room
// for. Somebody given containers before keeps the range they had.
func (s *Store) GiveCells(person string, ranges int) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var r int
	err = tx.QueryRow(`SELECT users_range FROM cells WHERE person = ?`, person).Scan(&r)
	switch {
	case err == nil:
		if _, err := tx.Exec(`UPDATE cells SET enabled = 1 WHERE person = ?`, person); err != nil {
			return 0, err
		}
	case errors.Is(err, sql.ErrNoRows):
		if err := tx.QueryRow(`SELECT COALESCE(MAX(users_range) + 1, 0) FROM cells`).Scan(&r); err != nil {
			return 0, err
		}
		if r >= ranges {
			return 0, ErrNoRange
		}
		if _, err := tx.Exec(`INSERT INTO cells (person, users_range, enabled) VALUES (?, ?, 1)`, person, r); err != nil {
			return 0, err
		}
	default:
		return 0, err
	}
	return r, tx.Commit()
}

// TakeCells stops a person running code in containers. Their range stays
// theirs.
func (s *Store) TakeCells(person string) error {
	_, err := s.db.Exec(`UPDATE cells SET enabled = 0 WHERE person = ?`, person)
	return err
}

// Cells reports a person's range of users and whether they may run code in
// containers now. held is false for somebody never given them, who has no
// range and so no container to look for.
func (s *Store) Cells(person string) (usersRange int, enabled, held bool, err error) {
	err = s.db.QueryRow(`SELECT users_range, enabled FROM cells WHERE person = ?`, person).Scan(&usersRange, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, false, nil
	}
	return usersRange, enabled, err == nil, err
}

// ---- devices ----

// ClassFull is a browser with a passkey: the one class that can approve.
const ClassFull = "full"

// Device is one passkey belonging to one person.
type Device struct {
	ID           string
	Person       string
	Name         string
	Class        string
	CredentialID []byte
	PublicKey    []byte
	SignCount    uint32
	// Narrowed false means the device reaches every persona of its person.
	// Narrowed true means only Personas, which may then be empty.
	Narrowed bool
	Personas []string
	// PRF is what the passkey last answered when asked for a secret; see
	// the PRF constants. PRFAsked says the passkey was made while asking.
	PRF      string
	PRFAsked bool
	// Recovering marks a device that came by a recover link and has not
	// yet opened its person's key itself. It reads nothing until it has.
	Recovering bool
	// PQTried is set once the device has been taken through making a
	// post-quantum passkey in place of its own, whether or not one was
	// made (RenewPasskey, SetPQTried).
	PQTried    bool
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// What a passkey answered when asked for the secret a person's
// conversations are sealed with.
const (
	PRFUnknown = ""        // not asked since the box began asking
	PRFYes     = "yes"     // a secret came back
	PRFEnabled = "enabled" // made saying it can give one; none seen yet
	PRFNo      = "no"      // it answered, with no secret
	PRFIgnored = "ignored" // the browser left the question out of its answer
)

// ValidPRF reports whether s is something a page may report.
func ValidPRF(s string) bool {
	switch s {
	case PRFYes, PRFEnabled, PRFNo, PRFIgnored:
		return true
	}
	return false
}

// Reaches reports whether the device may see the named persona. This is the
// one place the narrowing rule is read; every handler asks here.
func (d Device) Reaches(persona string) bool {
	if !d.Narrowed {
		return true
	}
	for _, p := range d.Personas {
		if p == persona {
			return true
		}
	}
	return false
}

const deviceCols = `id, person, name, class, credential_id, public_key, sign_count, narrowed, prf, prf_asked, recovering, pq_tried, created_at, last_seen_at`

func (s *Store) scanDevice(sc interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var created, seen string
	if err := sc.Scan(&d.ID, &d.Person, &d.Name, &d.Class, &d.CredentialID, &d.PublicKey,
		&d.SignCount, &d.Narrowed, &d.PRF, &d.PRFAsked, &d.Recovering, &d.PQTried, &created, &seen); err != nil {
		return Device{}, err
	}
	d.CreatedAt, d.LastSeenAt = parseTime(created), parseTime(seen)
	return d, nil
}

func (s *Store) loadPersonas(d *Device) error {
	if !d.Narrowed {
		return nil
	}
	rows, err := s.db.Query(`SELECT persona FROM device_personas WHERE device = ? ORDER BY persona`, d.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return err
		}
		d.Personas = append(d.Personas, p)
	}
	return rows.Err()
}

// Device returns one device by id.
func (s *Store) Device(id string) (Device, error) {
	d, err := s.scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, err
	}
	return d, s.loadPersonas(&d)
}

// DeviceByCredential finds the device a passkey belongs to. Sign-in starts
// from the credential the browser offers, not from a name somebody typed.
func (s *Store) DeviceByCredential(credentialID []byte) (Device, error) {
	d, err := s.scanDevice(s.db.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE credential_id = ?`, credentialID))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, err
	}
	return d, s.loadPersonas(&d)
}

// Devices lists a person's devices, oldest first.
func (s *Store) Devices(person string) ([]Device, error) {
	rows, err := s.db.Query(`SELECT `+deviceCols+` FROM devices WHERE person = ? ORDER BY created_at, id`, person)
	if err != nil {
		return nil, err
	}
	var out []Device
	for rows.Next() {
		d, err := s.scanDevice(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.loadPersonas(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// TouchDevice records a verified assertion: the new signature counter and the
// moment the device was last seen. The counter only rises. Two assertions
// checked at once are written in either order, and the lower written last
// would let a copy of the passkey answer with a count the box had already
// seen.
func (s *Store) TouchDevice(id string, signCount uint32) error {
	_, err := s.db.Exec(`UPDATE devices SET sign_count = max(sign_count, ?), last_seen_at = ? WHERE id = ?`,
		signCount, s.stamp(), id)
	return err
}

// DeviceRecovered records that a device which came by a recover link has
// opened its person's key itself, and is from here a device like any other
// of theirs.
func (s *Store) DeviceRecovered(id string) error {
	_, err := s.db.Exec(`UPDATE devices SET recovering = 0 WHERE id = ?`, id)
	return err
}

// SetDevicePRF records what a device's passkey answered when asked for a
// secret.
func (s *Store) SetDevicePRF(id, prf string) error {
	_, err := s.db.Exec(`UPDATE devices SET prf = ? WHERE id = ?`, prf, id)
	return err
}

// RenewPasskey puts a new passkey in place of a device's own: its credential,
// public key and counter, and what it answered when asked for a secret. The
// copy of the data key wrapped under the old passkey's secret goes in the
// same commit, since nothing will give that secret here again; the caller
// wraps a copy under the new one's. Copies under a key a browser keeps are
// the browser's, and stay. The device keeps its id, name, reach, sessions
// and notifications.
func (s *Store) RenewPasskey(id string, credential, publicKey []byte, count uint32, prf string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE devices SET credential_id = ?, public_key = ?, sign_count = ?, prf = ?, prf_asked = 1, pq_tried = 1 WHERE id = ?`,
		credential, publicKey, count, prf, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrPasskeyTaken
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM key_wraps WHERE device = ? AND kind = ?`, id, WrapPasskey); err != nil {
		return err
	}
	return tx.Commit()
}

// SetPQTried records that a device was taken through making a post-quantum
// passkey and none was made.
func (s *Store) SetPQTried(id string) error {
	_, err := s.db.Exec(`UPDATE devices SET pq_tried = 1 WHERE id = ?`, id)
	return err
}

// RemoveDevice deletes a person's device and, through the foreign keys, its
// sessions. It refuses to remove a person's last device: with no recovery
// path built, that would lock them out of everything they have here.
func (s *Store) RemoveDevice(person, id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRow(`SELECT person FROM devices WHERE id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != person) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := fullDeviceRemains(tx, person, id); err != nil {
		return err
	}
	if err := keyRemains(tx, person, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM devices WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrLastFull refuses a change that would leave a person with no device
// that reaches all of their personas.
//
// Only such a device can widen another, make a persona, or add a device
// that is not limited. Without one, nothing the person can do from any
// device gets that reach back, and the box has no way to hand it to them
// that does not also hand it to whoever holds a stolen session. So the last
// one is never narrowed and never removed.
var ErrLastFull = errors.New("this is your only device that reaches all your personas; give another device that reach first")

// ErrLastKey refuses to remove the one device that can open what its
// person has said, when nothing else can: no other device holds a copy of
// their key and they have no recovery key. Removing it would lose
// everything said so far, silently, to somebody tidying a list.
var ErrLastKey = errors.New("this is the only device that can open your conversations; sign in on another and touch its passkey first, so that it can too")

// keyRemains reports ErrLastKey if removing the device would leave the
// person's key with nothing that opens it.
func keyRemains(tx *sql.Tx, person, except string) error {
	var has, others int
	var recovery []byte
	if err := tx.QueryRow(`SELECT count(*) FROM key_wraps WHERE device = ?`, except).Scan(&has); err != nil {
		return err
	}
	if has == 0 {
		return nil
	}
	if err := tx.QueryRow(`SELECT count(*) FROM key_wraps w JOIN devices d ON d.id = w.device WHERE d.person = ? AND d.id != ?`,
		person, except).Scan(&others); err != nil {
		return err
	}
	err := tx.QueryRow(`SELECT recovery_wrapped FROM person_keys WHERE person = ?`, person).Scan(&recovery)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if others == 0 && len(recovery) == 0 {
		return ErrLastKey
	}
	return nil
}

// ErrWidens refuses, on the path that takes no passkey, a change that would
// let a device reach more than it does.
var ErrWidens = errors.New("that would let the device reach more than it does now")

// fullDeviceRemains reports ErrLastFull unless the person has an unnarrowed
// device other than the one named. One that came by a recover link and has
// opened nothing does not count: it reaches nothing yet, and may never.
func fullDeviceRemains(tx *sql.Tx, person, except string) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM devices WHERE person = ? AND narrowed = 0 AND recovering = 0 AND id != ?`, person, except).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrLastFull
	}
	return nil
}

// NarrowDevice limits a person's device to exactly personas, and only if
// that takes reach away. The check and the write are one transaction, so
// two requests arriving together cannot between them leave the device
// reaching more than either asked for.
func (s *Store) NarrowDevice(person, id string, personas []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var narrowed bool
	err = tx.QueryRow(`SELECT narrowed FROM devices WHERE id = ? AND person = ?`, id, person).Scan(&narrowed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if narrowed {
		rows, err := tx.Query(`SELECT persona FROM device_personas WHERE device = ?`, id)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				rows.Close()
				return err
			}
			have[p] = true
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, p := range personas {
			if !have[p] {
				return ErrWidens
			}
		}
	} else if err := fullDeviceRemains(tx, person, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE devices SET narrowed = 1 WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM device_personas WHERE device = ?`, id); err != nil {
		return err
	}
	for _, p := range personas {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO device_personas (device, persona) VALUES (?, ?)`, id, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetDevicePersonas sets which personas a person's device reaches. all true
// lifts any narrowing; otherwise the device reaches exactly personas.
//
// It is the path behind a passkey touch and may widen. NarrowDevice is the
// one that takes no touch. Narrowing through this one is still refused when
// it would leave no device that reaches everything.
func (s *Store) SetDevicePersonas(person, id string, all bool, personas []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !all {
		var narrowed bool
		err := tx.QueryRow(`SELECT narrowed FROM devices WHERE id = ? AND person = ?`, id, person).Scan(&narrowed)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !narrowed {
			if err := fullDeviceRemains(tx, person, id); err != nil {
				return err
			}
		}
	}
	res, err := tx.Exec(`UPDATE devices SET narrowed = ? WHERE id = ? AND person = ?`, !all, id, person)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM device_personas WHERE device = ?`, id); err != nil {
		return err
	}
	if !all {
		for _, p := range personas {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO device_personas (device, persona) VALUES (?, ?)`, id, p); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// Widens reports whether moving d to the given reach would let it see a
// persona it cannot see now.
func Widens(d Device, all bool, personas []string) bool {
	if !d.Narrowed {
		return false // it already reaches everything
	}
	if all {
		return true
	}
	for _, p := range personas {
		if !d.Reaches(p) {
			return true
		}
	}
	return false
}

// ---- sessions ----

// SessionTTL is how long a sign-in lasts. A session only reads and chats;
// everything that changes what the box will do later asks for the passkey
// again, so a long session costs less than it would elsewhere.
const SessionTTL = 30 * 24 * time.Hour

// SessionsPerDevice is how many sessions one device keeps. A device is a
// passkey, and a passkey its person's account syncs can sign in from more
// than one of their browsers at once, so it is more than one. Past it the
// oldest are ended: a browser that lost its cookie, or a private window that
// was closed, leaves a session nobody holds, and every one left counts as
// somebody signed in, which keeps their key open after they sign out.
const SessionsPerDevice = 4

// NewSession signs a device in, returning the token to put in its cookie.
// The device's oldest sessions beyond SessionsPerDevice are ended.
func (s *Store) NewSession(device string) (string, time.Time, error) {
	token := NewToken()
	expires := s.now().Add(SessionTTL)
	tx, err := s.db.Begin()
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO sessions (token_hash, device, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashToken(token), device, s.stamp(), expires.UTC().Format(time.RFC3339)); err != nil {
		return "", time.Time{}, err
	}
	// Ordered by when each was made, and among those made in one second by
	// the order they were written.
	if _, err := tx.Exec(`DELETE FROM sessions WHERE device = ? AND rowid NOT IN
		(SELECT rowid FROM sessions WHERE device = ? ORDER BY created_at DESC, rowid DESC LIMIT ?)`,
		device, device, SessionsPerDevice); err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// Session resolves a cookie's token to its device and that device's person.
// An expired session is deleted on the way out and reads as not found.
func (s *Store) Session(token string) (Device, Person, error) {
	if token == "" {
		return Device{}, Person{}, ErrNotFound
	}
	hash := hashToken(token)
	var device, expires string
	err := s.db.QueryRow(`SELECT device, expires_at FROM sessions WHERE token_hash = ?`, hash).Scan(&device, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, Person{}, ErrNotFound
	}
	if err != nil {
		return Device{}, Person{}, err
	}
	if !s.now().Before(parseTime(expires)) {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hash)
		return Device{}, Person{}, ErrNotFound
	}
	d, err := s.Device(device)
	if err != nil {
		return Device{}, Person{}, err
	}
	p, err := s.Person(d.Person)
	if err != nil {
		return Device{}, Person{}, err
	}
	return d, p, nil
}

// EndSession signs one session out.
func (s *Store) EndSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

// PruneSessions deletes every expired session.
func (s *Store) PruneSessions() error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, s.stamp())
	return err
}

// ---- one-time links ----

// The kinds of one-time link.
const (
	LinkSetup  = "setup"  // a fresh box's first person, who becomes the operator
	LinkInvite = "invite" // a new person
	LinkDevice = "device" // another device for an existing person
	// LinkRecover is a device for an existing person who has lost every
	// other: made by the operator, not by a device of theirs.
	LinkRecover = "recover"
)

// How long each kind of link stays good. A device link is the shortest: it is
// made by someone holding both devices at once.
const (
	SetupLinkTTL   = 24 * time.Hour
	InviteLinkTTL  = 72 * time.Hour
	DeviceLinkTTL  = 15 * time.Minute
	RecoverLinkTTL = 24 * time.Hour
)

// Link is a one-time link as it reads back. The token itself is never stored
// and is returned only by NewLink.
type Link struct {
	Kind      string
	Person    string
	Note      string
	ExpiresAt time.Time
}

// NewLink mints a one-time link and returns its token. A new setup link
// replaces any earlier one, so a box that printed a link nobody used does
// not accumulate ways in.
func (s *Store) NewLink(kind, person, note string, ttl time.Duration) (string, error) {
	token := NewToken()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if kind == LinkSetup {
		if _, err := tx.Exec(`DELETE FROM links WHERE kind = ?`, LinkSetup); err != nil {
			return "", err
		}
	}
	_, err = tx.Exec(`INSERT INTO links (token_hash, kind, person, note, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		hashToken(token), kind, person, note, s.stamp(), s.now().Add(ttl).UTC().Format(time.RFC3339))
	if err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// ErrLinkSpent is returned for a link that was used, has expired, or never
// existed. The three read the same on purpose: telling them apart would tell
// someone guessing tokens which guesses were once real.
var ErrLinkSpent = errors.New("this link has been used or has expired")

// ErrPasskeyTaken refuses a link redeemed with a passkey some device here
// already signs in with.
var ErrPasskeyTaken = errors.New("this passkey is already registered here")

func (s *Store) linkTx(q interface {
	QueryRow(string, ...any) *sql.Row
}, token string) (Link, error) {
	var l Link
	var expires string
	var used sql.NullString
	err := q.QueryRow(`SELECT kind, person, note, expires_at, used_at FROM links WHERE token_hash = ?`,
		hashToken(token)).Scan(&l.Kind, &l.Person, &l.Note, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrLinkSpent
	}
	if err != nil {
		return Link{}, err
	}
	l.ExpiresAt = parseTime(expires)
	if used.Valid || !s.now().Before(l.ExpiresAt) {
		return Link{}, ErrLinkSpent
	}
	return l, nil
}

// Link reads a one-time link without spending it, so a page can say what the
// link is for before asking for a passkey.
func (s *Store) Link(token string) (Link, error) {
	l, err := s.linkTx(s.db, token)
	if err != nil {
		return Link{}, err
	}
	if l.Kind == LinkSetup {
		// A setup link is good only while the box is empty, whatever its row
		// says. Otherwise a link printed and forgotten would mint a second
		// operator on a box that already has one.
		n, err := s.CountPeople()
		if err != nil {
			return Link{}, err
		}
		if n > 0 {
			return Link{}, ErrLinkSpent
		}
	}
	return l, nil
}

// Arrival is what a spent link creates.
type Arrival struct {
	// PersonID is the id a new person takes. The caller chooses it before the
	// passkey is made, because the passkey is created for that id and the two
	// have to agree; empty means pick one here. Ignored for a device link.
	PersonID string
	// PersonName names the new person. Ignored for a device link, which adds
	// to the person the link was made for.
	PersonName string
	DeviceName string
	Credential []byte
	PublicKey  []byte
	SignCount  uint32
	// Narrowed and Personas set the new device's reach from its first
	// moment. A device added from a narrowed device inherits that narrowing:
	// otherwise adding a device would be a way for a device limited to one
	// persona to mint one that reaches them all.
	Narrowed bool
	Personas []string
	// PRF is what the new passkey answered when asked for a secret as it
	// was made.
	PRF string
}

// Redeem spends a link and creates what it stands for, in one transaction: a
// person and their first device for a setup or invite link, a further device
// for a device or recover link. The link is marked used in the same commit that creates
// the rows, so two browsers racing on one link cannot both arrive.
//
// created reports whether a person was made, in which case the caller owes
// them a directory and a first persona.
func (s *Store) Redeem(token string, a Arrival) (d Device, p Person, created bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Device{}, Person{}, false, err
	}
	defer tx.Rollback()

	l, err := s.linkTx(tx, token)
	if err != nil {
		return Device{}, Person{}, false, err
	}
	now := s.stamp()
	switch l.Kind {
	case LinkSetup, LinkInvite:
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM people`).Scan(&n); err != nil {
			return Device{}, Person{}, false, err
		}
		if l.Kind == LinkSetup && n > 0 {
			return Device{}, Person{}, false, ErrLinkSpent
		}
		id := a.PersonID
		if id == "" {
			id = NewID()
		}
		p = Person{ID: id, Name: a.PersonName, Operator: l.Kind == LinkSetup, CreatedAt: parseTime(now)}
		if _, err := tx.Exec(`INSERT INTO people (id, name, operator, created_at) VALUES (?, ?, ?, ?)`,
			p.ID, p.Name, p.Operator, now); err != nil {
			return Device{}, Person{}, false, err
		}
		created = true
	case LinkDevice, LinkRecover:
		var createdAt string
		err := tx.QueryRow(`SELECT id, name, operator, created_at FROM people WHERE id = ?`, l.Person).
			Scan(&p.ID, &p.Name, &p.Operator, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return Device{}, Person{}, false, ErrLinkSpent
		}
		if err != nil {
			return Device{}, Person{}, false, err
		}
		p.CreatedAt = parseTime(createdAt)
	default:
		return Device{}, Person{}, false, fmt.Errorf("link of unknown kind %q", l.Kind)
	}

	d = Device{
		ID: NewID(), Person: p.ID, Name: a.DeviceName, Class: ClassFull,
		CredentialID: a.Credential, PublicKey: a.PublicKey, SignCount: a.SignCount,
		// Every passkey made from here on is made while asking.
		PRF: a.PRF, PRFAsked: true,
		CreatedAt: parseTime(now), LastSeenAt: parseTime(now),
	}
	// A new person's first device is never narrowed: it is the only way they
	// have in. The same goes for the device somebody gets back in with.
	if !created && l.Kind == LinkDevice && a.Narrowed {
		d.Narrowed, d.Personas = true, append([]string(nil), a.Personas...)
	}
	// Nobody of its person's vouched for a device that came by a recover
	// link, so it has yet to show that it is theirs.
	d.Recovering = l.Kind == LinkRecover
	if _, err := tx.Exec(`INSERT INTO devices (`+deviceCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Person, d.Name, d.Class, d.CredentialID, d.PublicKey, d.SignCount, d.Narrowed, d.PRF, d.PRFAsked, d.Recovering, d.PQTried, now, now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Device{}, Person{}, false, ErrPasskeyTaken
		}
		return Device{}, Person{}, false, err
	}
	for _, persona := range d.Personas {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO device_personas (device, persona) VALUES (?, ?)`, d.ID, persona); err != nil {
			return Device{}, Person{}, false, err
		}
	}
	if l.Kind == LinkRecover {
		// The link stands for "I have lost every device". Whatever is signed
		// in as this person is signed out, so that a link made for somebody
		// who had lost nothing does not sit beside their sessions quietly.
		if _, err := tx.Exec(`DELETE FROM sessions WHERE device IN (SELECT id FROM devices WHERE person = ?)`, p.ID); err != nil {
			return Device{}, Person{}, false, err
		}
	}
	if _, err := tx.Exec(`UPDATE links SET used_at = ? WHERE token_hash = ?`, now, hashToken(token)); err != nil {
		return Device{}, Person{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Device{}, Person{}, false, err
	}
	return d, p, created, nil
}

// PruneLinks deletes links that were used or have expired.
func (s *Store) PruneLinks() error {
	_, err := s.db.Exec(`DELETE FROM links WHERE used_at IS NOT NULL OR expires_at <= ?`, s.stamp())
	return err
}
