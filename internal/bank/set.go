// SPDX-License-Identifier: AGPL-3.0-or-later

package bank

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// sortByCreatedDesc orders merged records newest-first. Ties break on bank
// name then id so a merge across banks is deterministic — two banks adding
// records in the same RFC-3339 second must not reorder between calls, or a
// paged browse would skip and repeat rows.
func sortByCreatedDesc(recs []Record) {
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].CreatedAt.Equal(recs[j].CreatedAt) {
			return recs[i].CreatedAt.After(recs[j].CreatedAt)
		}
		if recs[i].Bank != recs[j].Bank {
			return recs[i].Bank < recs[j].Bank
		}
		return recs[i].ID > recs[j].ID
	})
}

// Set is what a bound session actually holds: the banks it may read, and the
// single bank it writes. It is the enforcement point, and
// the enforcement is structural rather than checked — a Set with no write bank
// has no reachable way to add a record, and a bank absent from the read set
// is a file this handle never opens.
//
// The zero Set is the designed default state, not a failure: a session with no
// binding recalls nothing and remembers nothing. Absence of memory is
// what default-deny *is*.
type Set struct {
	read  []*Bank
	write *Bank // nil ⇒ this session captures nothing
}

// NewSet builds a set from already-open banks. write must be one of read, or
// nil: a write target you cannot read is a bank you add facts to and can
// never check, whose failure mode is silent duplication with no way to notice.
// (A shared bank is never an ambient write target: writing across banks has
// to be an explicit act on its own path, not something a binding does in
// passing.)
func NewSet(read []*Bank, write *Bank) (*Set, error) {
	if write != nil && !slices.Contains(read, write) {
		return nil, fmt.Errorf("bank set writes %q but does not read it", write.Name())
	}
	return &Set{read: read, write: write}, nil
}

// Readable returns the names of the banks this set may read, in order.
func (s *Set) Readable() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.read))
	for _, b := range s.read {
		out = append(out, b.Name())
	}
	return out
}

// Writable returns the name of the bank this set captures into, or "" when it
// captures nothing.
func (s *Set) Writable() string {
	if s == nil || s.write == nil {
		return ""
	}
	return s.write.Name()
}

// Narrow returns a read-only sub-set restricted to the named banks, each of
// which must already be in this set's read list. It is the enforcement behind
// recall's optional bank filter: the narrowing can only
// ever be a subset of what the binding already authorised, and a name outside
// the read set is an error, never a widening — the one direction the field must
// not travel. Repeats collapse to one, so a bank is never searched twice.
//
// The result carries no write bank on purpose: a narrowed recall is a read, and
// nothing about scoping a search down should hand it a place to capture.
func (s *Set) Narrow(names []string) (*Set, error) {
	if s == nil {
		if len(names) == 0 {
			return &Set{}, nil
		}
		return nil, fmt.Errorf("bank %q is not in this session's read set", names[0])
	}
	pick := make([]*Bank, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if seen[n] {
			continue
		}
		b := s.readBank(n)
		if b == nil {
			return nil, fmt.Errorf("bank %q is not in this session's read set", n)
		}
		seen[n] = true
		pick = append(pick, b)
	}
	return &Set{read: pick, write: nil}, nil
}

// readBank returns the readable bank with this name, or nil if the set does not
// read it. The lookup is by name because that is what arrives on the wire; the
// set is small enough that a linear scan is the honest implementation.
func (s *Set) readBank(name string) *Bank {
	for _, b := range s.read {
		if b.Name() == name {
			return b
		}
	}
	return nil
}

// CanWrite reports whether this set has a capture target.
func (s *Set) CanWrite() bool { return s != nil && s.write != nil }

// CanRead reports whether this set can recall anything at all.
func (s *Set) CanRead() bool { return s != nil && len(s.read) > 0 }

// ErrNoWriteBank is returned when a capture is attempted by a session that
// bound no write bank. It is a legible refusal on purpose: a caller — and
// through it, a model — must be able to tell "I have no memory" from "the
// memory is empty", or it will hallucinate continuity.
var ErrNoWriteBank = fmt.Errorf("this session has no write bank: nothing was captured")

// Add writes a record into the set's write bank.
//
// Ambient capture always lands here, and classification is never consulted.
// The asymmetry is the argument: a fact stranded in the
// wrong-but-private bank is a recall miss, while a fact routed across the wall
// is an incident. Dumb-and-safe wins.
func (s *Set) Add(r Record) (int64, error) {
	if !s.CanWrite() {
		return 0, ErrNoWriteBank
	}
	return s.write.Add(r)
}

// Recall searches every readable bank and returns the best matches overall.
//
// This is a fan-out, not a join: each bank answers independently from its own
// index, and only the caller's already-authorised results are merged before
// ranking. Nothing derived is ever built across banks.
func (s *Set) Recall(query string, limit int) ([]Record, error) {
	return s.recallAt(query, limit, time.Now(), (*Bank).Search)
}

// RecallAny is Recall for records with any of the query's words. It is for
// when none has them all, and its caller says that is what it returns.
func (s *Set) RecallAny(query string, limit int) ([]Record, error) {
	return s.recallAt(query, limit, time.Now(), (*Bank).SearchAny)
}

// recallAt is Recall with an injected clock, so the recency term is testable
// against a fixed instant.
func (s *Set) recallAt(query string, limit int, now time.Time, search func(*Bank, string, int) ([]Scored, error)) ([]Record, error) {
	if !s.CanRead() {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	// Over-fetch relevance candidates *per bank* so re-ranking has room to
	// promote a slightly-less-relevant but important or recent record past a
	// bare keyword hit — and so a bank cannot be crowded out of the merged set
	// by another bank's volume before ranking has seen it.
	fetch := max(limit*4, 40)
	var cands []Scored
	for _, b := range s.read {
		got, err := search(b, query, fetch)
		if err != nil {
			return nil, fmt.Errorf("search bank %q: %w", b.Name(), err)
		}
		cands = append(cands, got...)
	}
	rank(cands, now)
	out := make([]Record, 0, min(limit, len(cands)))
	for i := range cands {
		if i >= limit {
			break
		}
		out = append(out, cands[i].Record)
	}
	return out, nil
}

// RecallNewest returns the records matching query across every readable bank,
// newest first, capped at limit — Recall without the ranking. Each bank is
// asked for limit rows, which is enough: the newest limit overall are among
// the union of each bank's newest limit.
func (s *Set) RecallNewest(query string, limit int) ([]Record, error) {
	if !s.CanRead() {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	var all []Record
	for _, b := range s.read {
		got, err := b.SearchNewest(query, limit)
		if err != nil {
			return nil, fmt.Errorf("search bank %q: %w", b.Name(), err)
		}
		all = append(all, got...)
	}
	sortByCreatedDesc(all)
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// Recent returns the newest records across every readable bank, capped at
// limit. Banks are merged by recency alone — no relevance to rank by.
func (s *Set) Recent(limit int) ([]Record, error) {
	if !s.CanRead() {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	var all []Record
	for _, b := range s.read {
		got, err := b.Recent(limit)
		if err != nil {
			return nil, fmt.Errorf("browse bank %q: %w", b.Name(), err)
		}
		all = append(all, got...)
	}
	sortByCreatedDesc(all)
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// Since returns records created at or after t across every readable bank,
// newest first.
func (s *Set) Since(t time.Time) ([]Record, error) {
	if !s.CanRead() {
		return nil, nil
	}
	var all []Record
	for _, b := range s.read {
		got, err := b.Since(t)
		if err != nil {
			return nil, fmt.Errorf("scan bank %q: %w", b.Name(), err)
		}
		all = append(all, got...)
	}
	sortByCreatedDesc(all)
	return all, nil
}

// Count returns the total record count across every readable bank — what a
// status line means by "how much is remembered", scoped to what this session
// may actually see.
func (s *Set) Count() (int, error) {
	if !s.CanRead() {
		return 0, nil
	}
	total := 0
	for _, b := range s.read {
		n, err := b.Count()
		if err != nil {
			return 0, fmt.Errorf("count bank %q: %w", b.Name(), err)
		}
		total += n
	}
	return total, nil
}
