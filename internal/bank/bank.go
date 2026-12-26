// SPDX-License-Identifier: AGPL-3.0-or-later

// Package bank is fintan's scoped memory: a bank is one
// self-contained SQLite file holding records and everything derived from
// them, and a conversation may only touch the banks its persona is bound to.
//
// The partition is a *file*, never a column. One forgotten `WHERE bank = ?`
// in any query — recall, FTS match, a future embedding scan — would leak
// everything; a file a process never opens cannot leak, "which files
// did this process open" is auditable from outside, and filesystem
// permissions can enforce it independently of anything in this package. At
// fintan's scale the cost of a file per bank is nothing.
//
// This package holds the *mechanics* — open, add, search, rank. It has no
// notion of who is asking: policy (which persona may read which bank, and
// which one it writes) lives with the person's store, and reaches a tool
// only as a Set. That split is what keeps the search half free of fintan's
// trust machinery, so it could be lifted into a shared library whole.
package bank

import (
	"database/sql"
	"embed"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	azstore "github.com/TaraTheStar/azoth/store"
)

// migrationFS carries the bank schema, applied at Open by azoth/store's
// shared runner. Deliberately its own tree, separate from the daemon store's:
// a bank and the daemon database have independent schema histories because
// they are independent files with independent lifetimes — a bank can be
// exported, copied, or deleted whole without the daemon's schema following.
//
//go:embed migrations/*.sql
var migrationFS embed.FS

// Bank is one open bank file.
type Bank struct {
	name string
	db   *sql.DB
}

// Open opens (creating if needed) the bank named name at path, applying
// pending migrations.
func Open(name, path string) (*Bank, error) {
	db, err := azstore.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open bank %q: %w", name, err)
	}
	if err := azstore.Migrate(db, migrationFS, "migrations"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate bank %q: %w", name, err)
	}
	return &Bank{name: name, db: db}, nil
}

// Name returns the bank's name.
func (b *Bank) Name() string { return b.name }

// Close closes the bank file.
func (b *Bank) Close() error { return b.db.Close() }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// Record is one memory entry. Bank is the bank it was read from — set on
// read, ignored on write (a record is written to the bank you called) — so a
// caller holding results merged from several readable banks can always say
// which one a line came from without a second lookup.
type Record struct {
	ID        int64
	Kind      string // note | working | word | digest
	Title     string
	Body      string
	URL       string
	CreatedAt time.Time

	Bank string // the bank it was read from; populated on read

	// OriginBank and OriginSession are provenance.
	// OriginBank defaults to the bank added to. OriginSession names the
	// writer — conv:<id>, or person — and stays empty when it is unknown
	// rather than being guessed.
	OriginBank    string
	OriginSession string
}

// Add writes a record into this bank. Kind defaults to "note" and
// OriginBank to this bank's name — a record is from where it was added
// unless a promotion says otherwise.
//
// This is the only write path. It takes no bank argument on purpose: which
// bank a record lands in is decided by which *handle* the caller holds, and
// a caller holding no writable bank cannot reach this method at all.
func (b *Bank) Add(r Record) (int64, error) {
	if r.Kind == "" {
		r.Kind = "note"
	}
	if r.OriginBank == "" {
		r.OriginBank = b.name
	}
	res, err := b.db.Exec(
		`INSERT INTO records (kind, title, body, url, created_at, origin_bank, origin_session)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.Kind, r.Title, r.Body, r.URL, now(), r.OriginBank, r.OriginSession)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Search returns this bank's candidates for a query, already relevance-ordered
// but *not* yet blended — ranking is the Set's job, because a blend computed
// per bank and then concatenated would rank each bank against itself rather
// than against the others.
//
// The query is arbitrary user text, reduced to safe FTS terms by ftsQuery, so
// punctuation and FTS operators can never make it a syntax error. A query with
// no searchable term (all punctuation) matches nothing.
func (b *Bank) Search(query string, fetch int) ([]Scored, error) {
	return b.search(ftsQuery(query), fetch)
}

// SearchAny is Search for records with any of the query's words rather than
// all of them.
func (b *Bank) SearchAny(query string, fetch int) ([]Scored, error) {
	return b.search(ftsAny(query), fetch)
}

func (b *Bank) search(match string, fetch int) ([]Scored, error) {
	if match == "" {
		return nil, nil
	}
	if fetch <= 0 {
		fetch = 40
	}
	// bm25 with a title boost — a term in the human-chosen title beats the
	// same term buried in a body; lower bm25 is better.
	rows, err := b.db.Query(
		`SELECT r.id, r.kind, r.title, r.body, r.url, r.created_at,
		        r.origin_bank, r.origin_session, bm25(records_fts, 5.0, 1.0) AS score
		 FROM records_fts JOIN records r ON r.id = records_fts.rowid
		 WHERE records_fts MATCH ? ORDER BY score LIMIT ?`, match, fetch)
	if err != nil {
		return nil, err
	}
	return b.scanScored(rows)
}

// SearchNewest returns this bank's records matching query, newest first,
// capped at limit. Relevance plays no part: a task keeping a ledger of
// near-identical records needs the latest one, and bm25 ranks those by length,
// which says nothing about which is current.
func (b *Bank) SearchNewest(query string, limit int) ([]Record, error) {
	match := ftsQuery(query)
	if match == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	rows, err := b.db.Query(
		`SELECT r.id, r.kind, r.title, r.body, r.url, r.created_at,
		        r.origin_bank, r.origin_session
		 FROM records_fts JOIN records r ON r.id = records_fts.rowid
		 WHERE records_fts MATCH ? ORDER BY r.id DESC LIMIT ?`, match, limit)
	if err != nil {
		return nil, err
	}
	return b.scanRecords(rows)
}

// Recent returns this bank's newest records first, capped at limit. The browse
// counterpart to Search: no query, no re-ranking, just what arrived most
// recently — which is what a person opening their memory wants before they
// know what they are looking for.
func (b *Bank) Recent(limit int) ([]Record, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := b.db.Query(
		`SELECT id, kind, title, body, url, created_at, origin_bank, origin_session
		 FROM records ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return b.scanRecords(rows)
}

// KindWorking is a persona's working knowledge: what it found out by doing
// the work, as against what it was told about its person. It is its own kind
// because its titles are listed to the persona on every turn, and a list
// that mixed in everything else it holds would be too long to ride there.
const KindWorking = "working"

// OfKind returns this bank's records of one kind, newest first, capped at
// limit, and how many of that kind there are in all.
func (b *Bank) OfKind(kind string, limit int) ([]Record, int, error) {
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM records WHERE kind = ?`, kind).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := b.db.Query(
		`SELECT id, kind, title, body, url, created_at, origin_bank, origin_session
		 FROM records WHERE kind = ? ORDER BY id DESC LIMIT ?`, kind, limit)
	if err != nil {
		return nil, 0, err
	}
	recs, err := b.scanRecords(rows)
	return recs, total, err
}

// Get returns one record by id, and whether there is one.
func (b *Bank) Get(id int64) (Record, bool, error) {
	rows, err := b.db.Query(
		`SELECT id, kind, title, body, url, created_at, origin_bank, origin_session
		 FROM records WHERE id = ?`, id)
	if err != nil {
		return Record{}, false, err
	}
	recs, err := b.scanRecords(rows)
	if err != nil || len(recs) == 0 {
		return Record{}, false, err
	}
	return recs[0], true, nil
}

// Since returns records created at or after t, newest first.
func (b *Bank) Since(t time.Time) ([]Record, error) {
	rows, err := b.db.Query(
		`SELECT id, kind, title, body, url, created_at, origin_bank, origin_session
		 FROM records WHERE created_at >= ? ORDER BY id DESC`,
		t.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	return b.scanRecords(rows)
}

// Count returns this bank's total record count.
func (b *Bank) Count() (int, error) {
	var n int
	err := b.db.QueryRow(`SELECT COUNT(*) FROM records`).Scan(&n)
	return n, err
}

func (b *Bank) scanRecords(rows *sql.Rows) ([]Record, error) {
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var created string
		if err := rows.Scan(&r.ID, &r.Kind, &r.Title, &r.Body, &r.URL,
			&created, &r.OriginBank, &r.OriginSession); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339, created)
		r.Bank = b.name
		out = append(out, r)
	}
	return out, rows.Err()
}

func (b *Bank) scanScored(rows *sql.Rows) ([]Scored, error) {
	defer rows.Close()
	var out []Scored
	for rows.Next() {
		var c Scored
		var created string
		if err := rows.Scan(&c.ID, &c.Kind, &c.Title, &c.Body, &c.URL,
			&created, &c.OriginBank, &c.OriginSession, &c.bm25); err != nil {
			return nil, err
		}
		c.CreatedAt, _ = time.Parse(time.RFC3339, created)
		c.Bank = b.name
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- ranking ----

// Recall ranking is score = wRelevance·relevance + wRecency·recency +
// wSalience·salience, each term in [0,1]. Relevance leads because the user
// typed a query; recency and salience break ties and give important or
// fresh records a nudge, never enough to overpower a real relevance gap.
// These are heuristic constants — tune them in daily use, not benchmarks.
const (
	wRelevance      = 1.0
	wRecency        = 0.3
	wSalience       = 0.3
	recencyHalfLife = 30 * 24 * time.Hour // a month-old record decays to half
)

// Scored is a candidate carrying its raw relevance and blended rank.
type Scored struct {
	Record
	bm25  float64 // FTS relevance, lower is a better match
	score float64 // blended rank, higher is better
}

// rank scores candidates in place and sorts them best-first. now is passed in
// so the recency term is testable against a fixed clock.
//
// When the candidates come from several banks, bm25 is normalised across the
// merged set — scores from different indexes end up compared. That is a
// ranking imprecision, not a containment one: every candidate here was already
// readable by the session that asked.
func rank(cands []Scored, now time.Time) {
	if len(cands) == 0 {
		return
	}
	// Normalize bm25 across the candidate set to relevance in [0,1] (best
	// match = 1). A single candidate, or an all-equal set, is relevance 1.
	minB, maxB := cands[0].bm25, cands[0].bm25
	for _, c := range cands {
		minB = math.Min(minB, c.bm25)
		maxB = math.Max(maxB, c.bm25)
	}
	span := maxB - minB
	for i := range cands {
		rel := 1.0
		if span > 0 {
			rel = (maxB - cands[i].bm25) / span // lower bm25 → higher relevance
		}
		age := max(now.Sub(cands[i].CreatedAt), 0)
		rec := math.Exp(-math.Ln2 * float64(age) / float64(recencyHalfLife))
		sal := salience(cands[i].Kind)
		cands[i].score = wRelevance*rel + wRecency*rec + wSalience*sal
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].score > cands[j].score
	})
}

// salience is how much a kind of record counts for on its own. Deliberate
// notes count most; digests matter; automatic one-liners are noisy. It
// is fixed per kind so ranking needs no model at all.
func salience(kind string) float64 {
	switch kind {
	case "note", KindWorking:
		return 1.0
	case "digest":
		return 0.8
	case "word":
		return 0.4
	default:
		return 0.6
	}
}

// ftsQuery turns arbitrary user text into a safe FTS5 MATCH expression:
// each run of letters or digits becomes a quoted prefix term, and the
// terms are implicitly AND-ed. Quoting defuses every FTS operator ("*",
// "-", '"', AND/OR/NEAR, parentheses); the trailing "*" makes each term a
// prefix so "network" finds "networking". Returns "" when nothing
// searchable survives — e.g. a query of pure punctuation.
func ftsQuery(query string) string {
	return strings.Join(ftsTerms(query), " ")
}

// ftsAny is ftsQuery with the terms OR-ed. A term is a prefix, so one of a
// letter or two would match nearly everything by itself: those are left out
// where the query has longer ones.
func ftsAny(query string) string {
	terms := ftsTerms(query)
	var long []string
	for _, t := range terms {
		if utf8.RuneCountInString(t) > len(`""*`)+2 {
			long = append(long, t)
		}
	}
	if len(long) > 0 {
		terms = long
	}
	return strings.Join(terms, " OR ")
}

func ftsTerms(query string) []string {
	terms := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	for i, t := range terms {
		terms[i] = `"` + t + `"*`
	}
	return terms
}
