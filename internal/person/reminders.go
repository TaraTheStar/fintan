// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TaraTheStar/fintan/internal/timing"
)

// Reminder is one deferred notice: a body to deliver and an instant to do it
// on. It is the whole object. There is no prompt, no command and no address
// in it, and that absence is why a persona may create one without an
// approval: nothing a reminder holds can instruct a later conversation.
type Reminder struct {
	ID int64
	// Persona is the persona it was set under, and Conversation the chat it
	// was set in. Both are provenance, and Persona also decides which devices
	// see the reminder and the notice it becomes.
	Persona      string
	Conversation string
	// Body is the literal words, delivered verbatim.
	Body  string
	Title string
	// Kind, Spec, TZ and NextFire are the timing vocabulary (package timing).
	// A one-shot retires by deleting its row.
	Kind      string
	Spec      string
	TZ        string
	NextFire  time.Time
	CreatedAt time.Time
}

// Location resolves TZ, falling back to the box's own location. An unknown
// zone fires in the wrong one, which is better than not firing and telling
// nobody.
func (r Reminder) Location() *time.Location {
	if r.TZ == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(r.TZ)
	if err != nil {
		return time.Local
	}
	return loc
}

// The bound on reminders. It is not containment, since a reminder grants
// nothing. It is volume: a persona that can create one can create ten
// thousand, and filling the queue should be an annoyance somebody can see and
// clear. Both refusals name the limit, because a silent drop would leave the
// person believing a reminder exists.
const (
	// MaxLiveReminders is how many may be pending at once, per person.
	MaxLiveReminders = 128
	// MaxReminderHorizon is how far ahead one may be set.
	MaxReminderHorizon = 365 * 24 * time.Hour
	// MaxReminderBody bounds the words one carries.
	MaxReminderBody = 2000
)

// SetReminder files a reminder, returning it with its id. now is passed
// rather than read so the horizon is measured on the clock the fire time was
// resolved against.
func (s *Store) SetReminder(r Reminder, now time.Time) (Reminder, error) {
	if r.Body == "" {
		return Reminder{}, fmt.Errorf("a reminder needs something to say")
	}
	if len(r.Body) > MaxReminderBody {
		return Reminder{}, fmt.Errorf("a reminder's words are limited to %d bytes", MaxReminderBody)
	}
	if r.Persona == "" {
		return Reminder{}, fmt.Errorf("a reminder is set under a persona")
	}
	if r.NextFire.IsZero() {
		return Reminder{}, fmt.Errorf("a reminder needs a time to arrive")
	}
	if r.NextFire.Sub(now) > MaxReminderHorizon {
		return Reminder{}, fmt.Errorf(
			"that is %s away; reminders reach at most %d days ahead",
			roundDays(r.NextFire.Sub(now)), int(MaxReminderHorizon.Hours()/24))
	}
	live, err := s.CountReminders()
	if err != nil {
		return Reminder{}, err
	}
	if live >= MaxLiveReminders {
		return Reminder{}, fmt.Errorf(
			"there are already %d reminders pending, which is the limit; one has to be cancelled first", live)
	}
	r.CreatedAt = now
	res, err := s.db.Exec(
		`INSERT INTO reminders (persona, conversation, body, title, kind, spec, tz, next_fire, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Persona, r.Conversation, r.Body, r.Title, r.Kind, r.Spec, r.TZ,
		r.NextFire.UTC().Format(time.RFC3339), r.CreatedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return Reminder{}, err
	}
	r.ID, err = res.LastInsertId()
	return r, err
}

const reminderCols = `id, persona, conversation, body, title, kind, spec, tz, next_fire, created_at`

func scanReminder(sc interface{ Scan(...any) error }) (Reminder, error) {
	var r Reminder
	var next, created string
	if err := sc.Scan(&r.ID, &r.Persona, &r.Conversation, &r.Body, &r.Title,
		&r.Kind, &r.Spec, &r.TZ, &next, &created); err != nil {
		return Reminder{}, err
	}
	r.NextFire, r.CreatedAt = parseTime(next), parseTime(created)
	return r, nil
}

// ListReminders returns every pending reminder, soonest first.
func (s *Store) ListReminders() ([]Reminder, error) {
	rows, err := s.db.Query(`SELECT ` + reminderCols + ` FROM reminders ORDER BY next_fire, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Reminder returns one by id. found is false, with no error, when it is
// absent: a one-shot that already arrived reads as gone.
func (s *Store) Reminder(id int64) (Reminder, bool, error) {
	r, err := scanReminder(s.db.QueryRow(`SELECT `+reminderCols+` FROM reminders WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Reminder{}, false, nil
	}
	if err != nil {
		return Reminder{}, false, err
	}
	return r, true, nil
}

// CountReminders reports how many are pending.
func (s *Store) CountReminders() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM reminders`).Scan(&n)
	return n, err
}

// ArmReminder persists a recurring reminder's recomputed next fire.
func (s *Store) ArmReminder(id int64, next time.Time) error {
	_, err := s.db.Exec(`UPDATE reminders SET next_fire = ? WHERE id = ?`, next.UTC().Format(time.RFC3339), id)
	return err
}

// CancelReminder deletes a reminder, reporting whether one existed. It is
// both a person clearing one they no longer want and a one-shot retiring
// after it has been delivered.
func (s *Store) CancelReminder(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM reminders WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func roundDays(d time.Duration) string {
	days := int(d.Hours() / 24)
	if days < 2 {
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", days)
}

// Recurrence says how a reminder repeats, the way somebody would say it.
func (r Reminder) Recurrence() string {
	switch r.Kind {
	case timing.KindEvery:
		return "every " + r.Spec
	case timing.KindDaily:
		return "daily at " + r.Spec
	case timing.KindCron:
		return "on the schedule " + r.Spec
	default:
		return "once"
	}
}

// ---- notices ----

// Notice is something the box has told its person. It stays here; an open
// page shows it.
type Notice struct {
	ID           int64
	Persona      string
	Conversation string
	Kind         string
	Title        string
	Body         string
	CreatedAt    time.Time
	ReadAt       time.Time // zero while unread
}

// NoticeReminder is the kind of a notice a due reminder becomes.
const NoticeReminder = "reminder"

// AddNotice records a notice and returns it with its id.
func (s *Store) AddNotice(n Notice) (Notice, error) {
	if n.Kind == "" {
		n.Kind = NoticeReminder
	}
	now := s.stamp()
	n.CreatedAt = parseTime(now)
	res, err := s.db.Exec(
		`INSERT INTO notices (persona, conversation, kind, title, body, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		n.Persona, n.Conversation, n.Kind, n.Title, n.Body, now)
	if err != nil {
		return Notice{}, err
	}
	if n.ID, err = res.LastInsertId(); err != nil {
		return Notice{}, err
	}
	// The oldest go once there are too many. A notice is a pointer to
	// something that already happened, and a repeating reminder nobody
	// tends would otherwise grow this table for as long as the box runs.
	if _, err := s.db.Exec(`DELETE FROM notices WHERE id <= ? - ?`, n.ID, MaxNotices); err != nil {
		return Notice{}, err
	}
	return n, nil
}

// MaxNotices is how many notices a person's store keeps.
const MaxNotices = 500

// Notices lists notices, newest first. unread true leaves out the ones
// already read.
func (s *Store) Notices(unread bool, limit int) ([]Notice, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, persona, conversation, kind, title, body, created_at, read_at FROM notices`
	if unread {
		q += ` WHERE read_at IS NULL`
	}
	q += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.db.Query(q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		var n Notice
		var created string
		var read sql.NullString
		if err := rows.Scan(&n.ID, &n.Persona, &n.Conversation, &n.Kind, &n.Title, &n.Body, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt = parseTime(created)
		if read.Valid {
			n.ReadAt = parseTime(read.String)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Notice returns one notice by id.
func (s *Store) Notice(id int64) (Notice, error) {
	var n Notice
	var created string
	var read sql.NullString
	err := s.db.QueryRow(`SELECT id, persona, conversation, kind, title, body, created_at, read_at FROM notices WHERE id = ?`, id).
		Scan(&n.ID, &n.Persona, &n.Conversation, &n.Kind, &n.Title, &n.Body, &created, &read)
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, ErrNotFound
	}
	if err != nil {
		return Notice{}, err
	}
	n.CreatedAt = parseTime(created)
	if read.Valid {
		n.ReadAt = parseTime(read.String)
	}
	return n, nil
}

// MarkNoticeRead marks one notice read.
func (s *Store) MarkNoticeRead(id int64) error {
	_, err := s.db.Exec(`UPDATE notices SET read_at = ? WHERE id = ? AND read_at IS NULL`, s.stamp(), id)
	return err
}
