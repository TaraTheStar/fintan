// SPDX-License-Identifier: AGPL-3.0-or-later

package box

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// PushKey returns the box's key for Web Push, making it with mint the first
// time. A browser subscribes under the key's public half and is refused
// under any other, so it is never made again once there is one.
func (s *Store) PushKey(mint func() ([]byte, error)) ([]byte, error) {
	var der []byte
	err := s.db.QueryRow(`SELECT der FROM push_key WHERE id = 1`).Scan(&der)
	if err == nil {
		return der, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if der, err = mint(); err != nil {
		return nil, err
	}
	// Two starts at once cannot both win: the second insert is ignored and
	// the first key read back.
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO push_key (id, der) VALUES (1, ?)`, der); err != nil {
		return nil, err
	}
	err = s.db.QueryRow(`SELECT der FROM push_key WHERE id = 1`).Scan(&der)
	return der, err
}

// PushSubscription is one device's subscription: where its browser is sent
// a pointer when a notice is filed, and which kinds of notice it chose.
type PushSubscription struct {
	Device   string
	Endpoint string
	P256DH   []byte
	Auth     []byte
	Kinds    []string
	// Gone says its push service answered that the subscription no longer
	// exists. Nothing is sent to it until the device subscribes again.
	Gone      bool
	CreatedAt time.Time
}

// Wants reports whether the subscription chose a kind of notice.
func (p PushSubscription) Wants(kind string) bool {
	for _, k := range p.Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// SetPushSubscription keeps a device's subscription, replacing the one
// before it: a browser has one at a time. The device must be the person's.
func (s *Store) SetPushSubscription(person string, p PushSubscription) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ownsDevice(tx, person, p.Device); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO push_subscriptions (device, endpoint, p256dh, auth, kinds, gone, created_at)
		VALUES (?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT (device) DO UPDATE SET endpoint = excluded.endpoint, p256dh = excluded.p256dh,
			auth = excluded.auth, kinds = excluded.kinds, gone = 0, created_at = excluded.created_at`,
		p.Device, p.Endpoint, p.P256DH, p.Auth, strings.Join(p.Kinds, ","), s.stamp()); err != nil {
		return err
	}
	return tx.Commit()
}

// SetPushKinds changes which kinds of notice a device's subscription chose.
// It reports ErrNotFound for a device with none.
func (s *Store) SetPushKinds(person, device string, kinds []string) error {
	res, err := s.db.Exec(`UPDATE push_subscriptions SET kinds = ?
		WHERE device = ? AND device IN (SELECT id FROM devices WHERE person = ?)`,
		strings.Join(kinds, ","), device, person)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RemovePushSubscription drops a device's subscription, if it has one.
func (s *Store) RemovePushSubscription(person, device string) error {
	_, err := s.db.Exec(`DELETE FROM push_subscriptions
		WHERE device = ? AND device IN (SELECT id FROM devices WHERE person = ?)`, device, person)
	return err
}

// MarkPushGone records that a subscription's push service said it no longer
// exists. Only the endpoint that was sent to is marked: the device may have
// subscribed again while the message was on its way.
func (s *Store) MarkPushGone(device, endpoint string) error {
	_, err := s.db.Exec(`UPDATE push_subscriptions SET gone = 1 WHERE device = ? AND endpoint = ?`, device, endpoint)
	return err
}

const pushCols = `device, endpoint, p256dh, auth, kinds, gone, created_at`

func scanPush(sc interface{ Scan(...any) error }) (PushSubscription, error) {
	var p PushSubscription
	var kinds, created string
	if err := sc.Scan(&p.Device, &p.Endpoint, &p.P256DH, &p.Auth, &kinds, &p.Gone, &created); err != nil {
		return PushSubscription{}, err
	}
	if kinds != "" {
		p.Kinds = strings.Split(kinds, ",")
	} else {
		p.Kinds = []string{}
	}
	p.CreatedAt = parseTime(created)
	return p, nil
}

// PushSubscriptionOf returns a device's subscription, and false if it has
// none.
func (s *Store) PushSubscriptionOf(device string) (PushSubscription, bool, error) {
	p, err := scanPush(s.db.QueryRow(`SELECT `+pushCols+` FROM push_subscriptions WHERE device = ?`, device))
	if errors.Is(err, sql.ErrNoRows) {
		return PushSubscription{}, false, nil
	}
	if err != nil {
		return PushSubscription{}, false, err
	}
	return p, true, nil
}

// PushSubscriptions returns the subscriptions of a person's devices,
// gone ones included, by device.
func (s *Store) PushSubscriptions(person string) (map[string]PushSubscription, error) {
	rows, err := s.db.Query(`SELECT `+pushCols+` FROM push_subscriptions
		WHERE device IN (SELECT id FROM devices WHERE person = ?)`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PushSubscription{}
	for rows.Next() {
		p, err := scanPush(rows)
		if err != nil {
			return nil, err
		}
		out[p.Device] = p
	}
	return out, rows.Err()
}

// ownsDevice reports ErrNotFound unless the device is the person's.
func ownsDevice(tx *sql.Tx, person, device string) error {
	var owner string
	err := tx.QueryRow(`SELECT person FROM devices WHERE id = ?`, device).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != person) {
		return ErrNotFound
	}
	return err
}
