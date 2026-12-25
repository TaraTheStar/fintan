// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Outside calendars: ones a person keeps somewhere else and brought in by
// their links. Their events are read here and changed nowhere.
//
// **The link is a secret and the words are somebody else's.** Whoever holds
// a link reads the calendar behind it, so it leaves this file only through
// LinkSecret, for the fetch. And an event's title, place and notes were
// written by whoever could put an event in that calendar, which with an
// invitation is anybody: they are content, never fact, and each reader of
// this store decides how much of them it passes on.

// The bounds on outside calendars.
const (
	// MaxLinks is how many outside calendars one person brings in.
	MaxLinks = 8
	// MaxLinkLabel bounds what a person calls one.
	MaxLinkLabel = 60
	maxLinkURL   = 2000
	// OutsideBack and OutsideAhead are the span of an outside calendar that
	// is kept, around the moment it was fetched.
	OutsideBack  = 30 * 24 * time.Hour
	OutsideAhead = 400 * 24 * time.Hour
	// LinkStaleAfter is how long a link fails before its person is told.
	LinkStaleAfter = 24 * time.Hour
	// outsideAlertsAhead is how far ahead the alerts of outside events are
	// queued. They are queued again well inside it.
	outsideAlertsAhead = 8 * 24 * time.Hour
)

// OutsideIDBase is where the numbers of outside events start, far above any
// a person's own events reach, so that one number names an event of either
// kind wherever an event is named.
const OutsideIDBase int64 = 1_000_000_000

// ErrOutside is what changing an outside event gets.
var ErrOutside error = &Refusal{"the event comes from an outside calendar and can only be read here; the one thing that can be set on it is its alerts"}

// Source says which outside calendar an event came from.
type Source struct {
	Link int64
	// Label is what its person called the calendar.
	Label string
	// Busy is false for an event that leaves its time free: a whole day, or
	// one its calendar marks so.
	Busy bool
	// OwnAlerts reports that the event's alerts were set on it, and are not
	// the ones its calendar's events have unless told otherwise.
	OwnAlerts bool
}

// Link is one outside calendar. It does not hold the link.
type Link struct {
	ID    int64
	Label string
	// Host is the part of the link that is shown.
	Host string
	// Alerts are the minutes before each of its events to tell its person,
	// for an event with none of its own.
	Alerts       []int
	CreatedAt    time.Time
	FetchedAt    time.Time // the last time it was read whole; zero if never
	TriedAt      time.Time
	FailingSince time.Time // zero while it is being read
	// Problem is why the last try failed, in words chosen here.
	Problem string
	// Every is how often the file asks to be fetched, or zero.
	Every     time.Duration
	Truncated bool
	// UnknownZones names the zones its file gave times in that nobody
	// described, whose times were read in its person's zone.
	UnknownZones []string
	// Events is how many times of its events are kept.
	Events int
}

// LinkFetch is what the fetch needs of a link, and nothing else may have.
type LinkFetch struct {
	URL      string
	ETag     string
	Modified string
}

// OutsideEvent is one time an outside event happens, as a fetch read it.
type OutsideEvent struct {
	UID      string
	Original time.Time
	Title    string
	Place    string
	Notes    string
	AllDay   bool
	// Start and End are instants, or for a whole day the first and the last
	// date at midnight UTC.
	Start time.Time
	End   time.Time
	TZ    string
	Busy  bool
}

// LinkMeta is what a fetch learned beside the events.
type LinkMeta struct {
	ETag         string
	Modified     string
	Every        time.Duration
	Truncated    bool
	UnknownZones []string
}

// NormalizeLink checks a link somebody pasted and returns it as it will be
// fetched, with the host that is shown for it. Only https is fetched; a
// webcal link is the same thing under another name.
func NormalizeLink(raw string) (link, host string, err error) {
	raw = strings.TrimSpace(raw)
	if !utf8.ValidString(raw) {
		return "", "", refuse("that is not a link: it should start with https://")
	}
	if len(raw) > maxLinkURL {
		return "", "", refuse("the link is longer than %d characters", maxLinkURL)
	}
	u, perr := url.Parse(raw)
	// The parse error is not repeated: it quotes what it was given.
	if perr != nil || u.Hostname() == "" {
		return "", "", refuse("that is not a link: it should start with https://")
	}
	// A colon in a host is an address's, and an address it must be.
	if h := u.Hostname(); strings.Contains(h, ":") && net.ParseIP(h) == nil {
		return "", "", refuse("that link names no host")
	}
	switch strings.ToLower(u.Scheme) {
	case "webcal", "webcals", "https":
		u.Scheme = "https"
	default:
		return "", "", refuse("only an https link is fetched")
	}
	u.Fragment = ""
	u.RawQuery = escapeQuery(u.RawQuery)
	// Written out, a link can grow: what it holds outside ASCII is escaped.
	// The limit is on what is kept.
	if link = u.String(); len(link) > maxLinkURL {
		return "", "", refuse("the link is longer than %d characters", maxLinkURL)
	}
	// Hosts are read more strictly under https than under webcal, and https
	// is how it will be fetched.
	if _, perr = url.Parse(link); perr != nil {
		return "", "", refuse("that link names no host")
	}
	return link, u.Hostname(), nil
}

// escapeQuery escapes what may not stand in a request as it is: spaces, and
// what is outside ASCII. url.URL does so for a path and leaves a query as it
// was written, and a server refuses a request with a space in it. What is
// escaped already stays as it is.
func escapeQuery(q string) string {
	var b strings.Builder
	for i := range len(q) {
		if c := q[i]; c <= ' ' || c >= 0x7f {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func checkLabel(label string) (string, error) {
	label = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, label)), " ")
	switch {
	case label == "":
		return "", refuse("an outside calendar needs a name")
	case len(label) > MaxLinkLabel:
		return "", refuse("the name is limited to %d bytes", MaxLinkLabel)
	}
	return label, nil
}

// checkAlerts normalises a list of alerts as an event's are.
func checkAlerts(in []int) ([]int, error) {
	if len(in) > MaxEventAlerts {
		return nil, refuse("an event carries at most %d alerts", MaxEventAlerts)
	}
	seen := map[int]bool{}
	var out []int
	for _, m := range in {
		if m < 0 || m > MaxAlertMinutes {
			return nil, refuse("an alert comes at most %d days before its event", MaxAlertMinutes/(24*60))
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Ints(out)
	return out, nil
}

func joinInts(in []int) string {
	parts := make([]string, len(in))
	for i, m := range in {
		parts[i] = strconv.Itoa(m)
	}
	return strings.Join(parts, ",")
}

func splitInts(s string) []int {
	var out []int
	for _, f := range strings.Split(s, ",") {
		if m, err := strconv.Atoi(f); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// CheckLink reports whether an outside calendar could be added as it is
// asked for, and returns its name, link and host as they would be kept. It
// is asked before its person is shown what they are approving, so that
// nothing they approve is then refused for a reason known beforehand.
func (s *Store) CheckLink(label, raw string) (name, link, host string, err error) {
	if name, err = checkLabel(label); err != nil {
		return "", "", "", err
	}
	if link, host, err = NormalizeLink(raw); err != nil {
		return "", "", "", err
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM calendar_links`).Scan(&n); err != nil {
		return "", "", "", err
	}
	if n >= MaxLinks {
		return "", "", "", refuse("you already have %d outside calendars, which is the limit; one has to be removed first", n)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM calendar_links WHERE label = ?`, name).Scan(&n); err != nil {
		return "", "", "", err
	}
	if n > 0 {
		return "", "", "", refuse("you already have an outside calendar called %q", name)
	}
	return name, link, host, nil
}

// AddLink brings an outside calendar in. Nothing is fetched here.
func (s *Store) AddLink(label, raw string, now time.Time) (Link, error) {
	label, link, host, err := s.CheckLink(label, raw)
	if err != nil {
		return Link{}, err
	}
	res, err := s.db.Exec(`INSERT INTO calendar_links (label, url, host, created_at) VALUES (?, ?, ?, ?)`, label, link, host, stamp(now))
	if err != nil {
		return Link{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Link{}, err
	}
	return s.Link(id)
}

const linkCols = `l.id, l.label, l.host, l.alerts, l.created_at, l.fetched_at, l.tried_at, l.failing_since, l.problem, l.every_s, l.truncated, l.unknown_zones,
	(SELECT count(*) FROM outside_events e WHERE e.link = l.id)`

func scanLink(sc interface{ Scan(...any) error }) (Link, error) {
	var l Link
	var alerts, created, fetched, tried, failing, zones string
	var every int64
	if err := sc.Scan(&l.ID, &l.Label, &l.Host, &alerts, &created, &fetched, &tried, &failing, &l.Problem, &every, &l.Truncated, &zones, &l.Events); err != nil {
		return Link{}, err
	}
	if zones != "" {
		l.UnknownZones = strings.Split(zones, "\n")
	}
	l.Alerts = splitInts(alerts)
	l.CreatedAt, l.FetchedAt, l.TriedAt, l.FailingSince = parseTime(created), parseTime(fetched), parseTime(tried), parseTime(failing)
	l.Every = time.Duration(every) * time.Second
	return l, nil
}

// Links returns a person's outside calendars, the first added first.
func (s *Store) Links() ([]Link, error) {
	rows, err := s.db.Query(`SELECT ` + linkCols + ` FROM calendar_links l ORDER BY l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Link
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Link returns one outside calendar.
func (s *Store) Link(id int64) (Link, error) {
	l, err := scanLink(s.db.QueryRow(`SELECT `+linkCols+` FROM calendar_links l WHERE l.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	return l, err
}

// LinkSecret returns the link itself and what it last answered with. It is
// for the fetch: nothing that answers a page or a model may call it.
func (s *Store) LinkSecret(id int64) (LinkFetch, error) {
	var f LinkFetch
	err := s.db.QueryRow(`SELECT url, etag, modified FROM calendar_links WHERE id = ?`, id).Scan(&f.URL, &f.ETag, &f.Modified)
	if errors.Is(err, sql.ErrNoRows) {
		return LinkFetch{}, ErrNotFound
	}
	return f, err
}

// RemoveLink takes an outside calendar away with every event and alert of
// it, at once, reporting whether it was there.
func (s *Store) RemoveLink(id int64) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM outside_alerts WHERE key IN (SELECT id FROM outside_keys WHERE link = ?)`,
		`DELETE FROM outside_events WHERE link = ?`,
		`DELETE FROM outside_keys WHERE link = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return false, err
		}
	}
	res, err := tx.Exec(`DELETE FROM calendar_links WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// SetLinkAlerts sets the alerts every event of an outside calendar has
// unless it has its own.
func (s *Store) SetLinkAlerts(id int64, alerts []int, now time.Time) error {
	alerts, err := checkAlerts(alerts)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE calendar_links SET alerts = ? WHERE id = ?`, joinInts(alerts), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := queueOutsideAlerts(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// LinkRead replaces what is kept of an outside calendar with what a fetch
// read, and records that it was read.
func (s *Store) LinkRead(id int64, events []OutsideEvent, meta LinkMeta, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE calendar_links SET fetched_at = ?, tried_at = ?, failing_since = '', problem = '', told = 0,
		etag = ?, modified = ?, every_s = ?, truncated = ?, unknown_zones = ? WHERE id = ?`,
		stamp(now), stamp(now), meta.ETag, meta.Modified, int64(meta.Every/time.Second), meta.Truncated, strings.Join(meta.UnknownZones, "\n"), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM outside_events WHERE link = ?`, id); err != nil {
		return err
	}
	keys := map[string]int64{}
	rows, err := tx.Query(`SELECT uid, id FROM outside_keys WHERE link = ?`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uid string
		var key int64
		if err := rows.Scan(&uid, &key); err != nil {
			rows.Close()
			return err
		}
		keys[uid] = key
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, e := range events {
		key, ok := keys[e.UID]
		if !ok {
			res, err := tx.Exec(`INSERT INTO outside_keys (link, uid) VALUES (?, ?)`, id, e.UID)
			if err != nil {
				return err
			}
			if key, err = res.LastInsertId(); err != nil {
				return err
			}
			keys[e.UID] = key
		}
		seen[key] = true
		starts, ends := stamp(e.Start), stamp(e.End)
		if e.AllDay {
			starts, ends = e.Start.Format(dayLayout), e.End.Format(dayLayout)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO outside_events (link, key, occurrence, title, place, notes, all_day, starts, ends, tz, busy)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, key, stamp(e.Original), e.Title, e.Place, e.Notes, e.AllDay, starts, ends, e.TZ, e.Busy); err != nil {
			return err
		}
	}
	// A number is kept for an event that is gone only while an alert set on
	// it would be lost with it: a file that came back empty once should not
	// undo what its person set.
	for uid, key := range keys {
		if seen[key] {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM outside_keys WHERE id = ? AND own_alerts = 0`, key); err != nil {
			return fmt.Errorf("forgetting %q: %w", uid, err)
		}
	}
	if err := queueOutsideAlerts(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// LinkUnchanged records a fetch that was told nothing had changed.
func (s *Store) LinkUnchanged(id int64, now time.Time) error {
	_, err := s.db.Exec(`UPDATE calendar_links SET fetched_at = ?, tried_at = ?, failing_since = '', problem = '', told = 0 WHERE id = ?`,
		stamp(now), stamp(now), id)
	return err
}

// LinkFailed records a fetch that failed, with why, in words that are the
// caller's and never an error's own. tell is true the one time its person
// should be told: when it has been failing for LinkStaleAfter.
func (s *Store) LinkFailed(id int64, problem string, now time.Time) (tell bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var since string
	var told bool
	err = tx.QueryRow(`SELECT failing_since, told FROM calendar_links WHERE id = ?`, id).Scan(&since, &told)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if since == "" {
		since = stamp(now)
	}
	tell = !told && now.Sub(parseTime(since)) >= LinkStaleAfter
	if _, err := tx.Exec(`UPDATE calendar_links SET tried_at = ?, failing_since = ?, problem = ?, told = ? WHERE id = ?`,
		stamp(now), since, problem, told || tell, id); err != nil {
		return false, err
	}
	return tell, tx.Commit()
}

// ---- reading outside events ----

const outsideCols = `e.key, e.occurrence, e.title, e.place, e.notes, e.all_day, e.starts, e.ends, e.tz, e.busy,
	l.id, l.label, l.alerts, k.own_alerts, k.alerts`

const outsideFrom = ` FROM outside_events e JOIN outside_keys k ON k.id = e.key JOIN calendar_links l ON l.id = e.link `

// scanOutside reads one time of an outside event as an occurrence of an
// Event, numbered from OutsideIDBase and marked with where it came from.
func scanOutside(sc interface{ Scan(...any) error }) (Occurrence, error) {
	var e Event
	var src Source
	var key int64
	var occ, starts, ends, linkAlerts, ownAlerts string
	if err := sc.Scan(&key, &occ, &e.Title, &e.Place, &e.Notes, &e.AllDay, &starts, &ends, &e.TZ, &src.Busy,
		&src.Link, &src.Label, &linkAlerts, &src.OwnAlerts, &ownAlerts); err != nil {
		return Occurrence{}, err
	}
	e.ID, e.From = OutsideIDBase+key, &src
	e.Alerts = splitInts(linkAlerts)
	if src.OwnAlerts {
		e.Alerts = splitInts(ownAlerts)
	}
	loc := e.Location()
	if e.AllDay {
		// A date is taken as written and placed here, never converted.
		e.Start, _ = time.ParseInLocation(dayLayout, starts, loc)
		e.End, _ = time.ParseInLocation(dayLayout, ends, loc)
	} else {
		e.Start, e.End = parseTime(starts).In(loc), parseTime(ends).In(loc)
	}
	return Occurrence{Event: e, Start: e.Start, End: e.End, Original: e.Start}, nil
}

func (s *Store) outside(q queryer, where string, args ...any) ([]Occurrence, error) {
	rows, err := q.Query(`SELECT `+outsideCols+outsideFrom+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Occurrence
	for rows.Next() {
		o, err := scanOutside(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// within reports whether an occurrence overlaps [from, to).
func (o Occurrence) within(from, to time.Time) bool {
	if !o.Start.Before(to) {
		return false
	}
	return o.Until().After(from) || (!o.Event.AllDay && o.Start.Equal(o.End) && !o.Start.Before(from))
}

// outsideBetween returns the times of outside events that overlap [from, to).
func (s *Store) outsideBetween(from, to time.Time) ([]Occurrence, error) {
	// Dates and instants are both stored as text that sorts, so the rows are
	// narrowed with two days to spare and measured exactly afterwards.
	lo := from.AddDate(0, 0, -2).UTC().Format(dayLayout)
	hi := to.AddDate(0, 0, 2).UTC().Format(dayLayout)
	all, err := s.outside(s.db, `WHERE e.ends >= ? AND e.starts <= ?`, lo, hi)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, o := range all {
		if o.within(from, to) {
			out = append(out, o)
		}
	}
	return out, nil
}

// pick chooses the time of an event that stands for it: the soonest that is
// not over, or failing that the latest.
func pick(os []Occurrence, now time.Time) Occurrence {
	sort.SliceStable(os, func(i, j int) bool { return os[i].Start.Before(os[j].Start) })
	for _, o := range os {
		if o.Until().After(now) {
			return o
		}
	}
	return os[len(os)-1]
}

// outsideEvent returns an outside event by its number, as the time of it
// that stands for it.
func (s *Store) outsideEvent(q queryer, id int64) (Event, bool, error) {
	os, err := s.outside(q, `WHERE e.key = ?`, id-OutsideIDBase)
	if err != nil || len(os) == 0 {
		return Event{}, false, err
	}
	return pick(os, time.Now()).Event, true, nil
}

// searchOutside finds outside events by the words in them, one for each
// event however often it comes round.
func (s *Store) searchOutside(conds []string, args []any, limit int) ([]Event, error) {
	os, err := s.outside(s.db, `WHERE `+strings.Join(conds, ` AND `)+` ORDER BY e.starts LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	byID := map[int64][]Occurrence{}
	var order []int64
	for _, o := range os {
		if _, ok := byID[o.Event.ID]; !ok {
			order = append(order, o.Event.ID)
		}
		byID[o.Event.ID] = append(byID[o.Event.ID], o)
	}
	now := time.Now()
	var out []Event
	for _, id := range order {
		out = append(out, pick(byID[id], now).Event)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// setOutsideAlerts sets the alerts of one outside event, in place of the
// ones its calendar's events have. own false puts it back on those.
func (s *Store) setOutsideAlerts(id int64, alerts []int, own bool, now time.Time) (Event, error) {
	alerts, err := checkAlerts(alerts)
	if err != nil {
		return Event{}, err
	}
	if !own {
		alerts = nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE outside_keys SET own_alerts = ?, alerts = ? WHERE id = ?`, own, joinInts(alerts), id-OutsideIDBase)
	if err != nil {
		return Event{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Event{}, ErrNotFound
	}
	if err := queueOutsideAlerts(tx, now); err != nil {
		return Event{}, err
	}
	e, found, err := s.outsideEvent(tx, id)
	if err != nil {
		return Event{}, err
	}
	if !found {
		return Event{}, ErrNotFound
	}
	return e, tx.Commit()
}

// ResetOutsideAlerts puts an outside event back on the alerts its calendar's
// events have.
func (s *Store) ResetOutsideAlerts(id int64, now time.Time) (Event, error) {
	if id < OutsideIDBase {
		return Event{}, refuse("that is not an outside event")
	}
	return s.setOutsideAlerts(id, nil, false, now)
}

// ---- alerts of outside events ----

// queueOutsideAlerts makes the alerts still to come of every outside event
// again: the ones that fall due within outsideAlertsAhead. One that has
// already come due is left for its delivery, unless its event is gone.
//
// An alert still in the queue keeps its row, and so its number. The driver
// may be delivering it while this runs, and it records the delivery by that
// number; were the row made again, the delivery would find nothing to mark
// and the alert would fire a second time.
func queueOutsideAlerts(tx *sql.Tx, now time.Time) error {
	if _, err := tx.Exec(`DELETE FROM outside_alerts WHERE NOT EXISTS
		(SELECT 1 FROM outside_events e WHERE e.key = outside_alerts.key AND e.occurrence = outside_alerts.occurrence)`); err != nil {
		return err
	}
	until := now.Add(outsideAlertsAhead)
	lo := now.AddDate(0, 0, -2).UTC().Format(dayLayout)
	hi := until.Add(MaxAlertMinutes*time.Minute).AddDate(0, 0, 2).UTC().Format(dayLayout)
	rows, err := tx.Query(`SELECT `+outsideCols+`, e.occurrence`+outsideFrom+`WHERE e.starts >= ? AND e.starts <= ?
		AND ((k.own_alerts = 1 AND k.alerts <> '') OR (k.own_alerts = 0 AND l.alerts <> ''))`, lo, hi)
	if err != nil {
		return err
	}
	type due struct {
		key     int64
		occ     string
		minutes int
		fire    time.Time
	}
	var queue []due
	for rows.Next() {
		var occ string
		o, err := scanOutside(tailed{rows, []any{&occ}})
		if err != nil {
			rows.Close()
			return err
		}
		for _, m := range o.Event.Alerts {
			fire := o.Start.Add(-time.Duration(m) * time.Minute)
			if fire.After(now) && !fire.After(until) {
				queue = append(queue, due{o.Event.ID - OutsideIDBase, occ, m, fire})
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	type which struct {
		key     int64
		occ     string
		minutes int
	}
	kept := make(map[which]bool, len(queue))
	for _, d := range queue {
		kept[which{d.key, d.occ, d.minutes}] = true
	}
	rows, err = tx.Query(`SELECT id, key, occurrence, minutes FROM outside_alerts WHERE fire_at > ?`, stamp(now))
	if err != nil {
		return err
	}
	var gone []int64
	for rows.Next() {
		var id int64
		var w which
		if err := rows.Scan(&id, &w.key, &w.occ, &w.minutes); err != nil {
			rows.Close()
			return err
		}
		if !kept[w] {
			gone = append(gone, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range gone {
		if _, err := tx.Exec(`DELETE FROM outside_alerts WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, d := range queue {
		if _, err := tx.Exec(`INSERT INTO outside_alerts (key, occurrence, minutes, fire_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (key, occurrence, minutes) DO UPDATE SET fire_at = excluded.fire_at WHERE outside_alerts.fire_at > ?`,
			d.key, d.occ, d.minutes, stamp(d.fire), stamp(now)); err != nil {
			return err
		}
	}
	return nil
}

// tailed scans a row with more columns after an outside event's own.
type tailed struct {
	rows *sql.Rows
	last []any
}

func (t tailed) Scan(dest ...any) error { return t.rows.Scan(append(dest, t.last...)...) }

// QueueOutsideAlerts makes the alerts of outside events again. It is called
// as time passes, since only the near ones are kept queued.
func (s *Store) QueueOutsideAlerts(now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := queueOutsideAlerts(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingOutsideAlerts returns the queued alerts of outside events, soonest
// first, numbered from OutsideIDBase as their events are.
func (s *Store) PendingOutsideAlerts() ([]Alert, error) {
	rows, err := s.db.Query(`SELECT ` + outsideCols + `, a.id, a.minutes, a.fire_at` + outsideFrom +
		`JOIN outside_alerts a ON a.key = e.key AND a.occurrence = e.occurrence ORDER BY a.fire_at, a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		var fire string
		o, err := scanOutside(tailed{rows, []any{&a.ID, &a.Minutes, &fire}})
		if err != nil {
			return nil, err
		}
		a.ID += OutsideIDBase
		a.Event, a.Occurrence, a.FireAt = o.Event, o.Start, parseTime(fire)
		out = append(out, a)
	}
	return out, rows.Err()
}

// OutsideAlertDelivered retires a delivered alert of an outside event,
// reporting whether it was still there.
func (s *Store) OutsideAlertDelivered(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM outside_alerts WHERE id = ?`, id-OutsideIDBase)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
