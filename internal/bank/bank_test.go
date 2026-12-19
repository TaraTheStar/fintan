// SPDX-License-Identifier: AGPL-3.0-or-later

package bank

import (
	"path/filepath"
	"testing"
	"time"
)

// openBank returns a single throwaway bank.
func openBank(t *testing.T, name string) *Bank {
	t.Helper()
	b, err := Open(name, filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

// openSet returns a set reading and writing one bank — the ordinary
// single-context shape.
func openSet(t *testing.T, name string) *Set {
	t.Helper()
	b := openBank(t, name)
	s, err := NewSet([]*Bank{b}, b)
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	return s
}

func TestRecordsSearchAndSince(t *testing.T) {
	s := openSet(t, "main")
	if _, err := s.Add(Record{Title: "release: gofeed v2", Body: "rss parsing"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(Record{Kind: "word", Title: "unrelated"}); err != nil {
		t.Fatal(err)
	}
	found, err := s.Recall("gofeed", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 {
		t.Fatalf("search = %+v", found)
	}
	since, err := s.Since(time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(since) != 2 {
		t.Fatalf("since = %d records, want 2", len(since))
	}
	n, err := s.Count()
	if err != nil || n != 2 {
		t.Fatalf("count = %d err=%v", n, err)
	}
}

func TestSearchRecordsFTS(t *testing.T) {
	s := openSet(t, "main")
	add := func(title, body string) {
		t.Helper()
		if _, err := s.Add(Record{Title: title, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	add("docker networking", "how bridge networks route between containers")
	add("kubernetes ingress", "routing external traffic to services")
	add("git rebase", "rewriting commit history")

	// Prefix: "network" must find "networking" (LIKE-substring could too,
	// but this proves the FTS prefix term works).
	got, err := s.Recall("network", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "docker networking" {
		t.Fatalf("prefix search = %+v", got)
	}

	// Multi-word AND across title and body: both terms must be present.
	got, err = s.Recall("routing traffic", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "kubernetes ingress" {
		t.Fatalf("AND search = %+v", got)
	}

	// Relevance ranking: a query matching a title should rank that record
	// above one matching only the body. "routing" appears in the k8s body
	// and the docker body; add a record with it in the title.
	add("routing tables", "the kernel picks a route")
	got, err = s.Recall("routing", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 {
		t.Fatalf("routing search returned %d, want >=2", len(got))
	}
	if got[0].Title != "routing tables" {
		t.Errorf("top hit = %q, want title match to rank first", got[0].Title)
	}
}

// TestSearchRecordsSanitizes proves arbitrary punctuation and FTS
// operators in a query never produce a SQL/syntax error — the failure
// mode LIKE never had and MATCH would without ftsQuery.
func TestSearchRecordsSanitizes(t *testing.T) {
	s := openSet(t, "main")
	if _, err := s.Add(Record{Title: "c++ notes", Body: "operator overloading and templates"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`c++`,
		`"unterminated`,
		`foo-bar`,
		`AND OR NOT NEAR`,
		`* ( ) :`,
		`   `,
		``,
	} {
		got, err := s.Recall(q, 10)
		if err != nil {
			t.Errorf("query %q errored: %v", q, err)
		}
		_ = got // only asserting no error / no panic
	}

	// A real term still lands after the operator noise is stripped.
	got, err := s.Recall(`c++ templates!!!`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("sanitized real query = %+v", got)
	}
}

// TestRankBlend exercises the re-rank directly, with a fixed clock, so
// recency and salience effects are deterministic — independent of the FTS
// layer.
func TestRankBlend(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)

	// Salience tie-break: two candidates with identical relevance (same
	// bm25) and near-identical age; the deliberate note must outrank the
	// automatic one-liner.
	cands := []Scored{
		{Record: Record{ID: 1, Kind: "word", CreatedAt: now.Add(-time.Hour)}, bm25: -2.0},
		{Record: Record{ID: 2, Kind: "note", CreatedAt: now.Add(-time.Hour)}, bm25: -2.0},
	}
	rank(cands, now)
	if cands[0].ID != 2 {
		t.Errorf("salience tie-break: top = id %d (%s), want the note (id 2)", cands[0].ID, cands[0].Kind)
	}

	// Recency tie-break: identical relevance and salience, different age;
	// the fresher record wins.
	cands = []Scored{
		{Record: Record{ID: 1, Kind: "note", CreatedAt: now.Add(-90 * 24 * time.Hour)}, bm25: -2.0},
		{Record: Record{ID: 2, Kind: "note", CreatedAt: now.Add(-1 * time.Hour)}, bm25: -2.0},
	}
	rank(cands, now)
	if cands[0].ID != 2 {
		t.Errorf("recency tie-break: top = id %d, want the fresher (id 2)", cands[0].ID)
	}

	// Relevance still dominates: a much better bm25 wins despite lower
	// salience and greater age — recency/salience nudge, they don't rule.
	cands = []Scored{
		{Record: Record{ID: 1, Kind: "word", CreatedAt: now.Add(-30 * 24 * time.Hour)}, bm25: -10.0}, // strong match
		{Record: Record{ID: 2, Kind: "note", CreatedAt: now}, bm25: -1.0},                            // weak match, salient, fresh
	}
	rank(cands, now)
	if cands[0].ID != 1 {
		t.Errorf("relevance dominance: top = id %d, want the strong match (id 1)", cands[0].ID)
	}
}

// Add stamps the bank it landed in as the record's origin, and carries the
// caller's session through. Provenance is the thing a containment failure is
// cleaned up with, so it has to survive the round trip.
func TestAddStampsProvenance(t *testing.T) {
	s := openSet(t, "main")
	if _, err := s.Add(Record{Title: "a fact", OriginSession: "conv:first"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("recent = %d records, want 1", len(got))
	}
	if got[0].OriginBank != "main" {
		t.Errorf("origin bank = %q, want %q", got[0].OriginBank, "main")
	}
	if got[0].OriginSession != "conv:first" {
		t.Errorf("origin session = %q, want conv:first", got[0].OriginSession)
	}
	if got[0].Bank != "main" {
		t.Errorf("bank = %q, want main", got[0].Bank)
	}
}

func TestOfKindIsNewestFirstCappedAndCounted(t *testing.T) {
	b := openBank(t, "own")
	for _, title := range []string{"one", "two", "three"} {
		if _, err := b.Add(Record{Kind: KindWorking, Title: title}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Add(Record{Title: "about " + title}); err != nil {
			t.Fatal(err)
		}
	}
	recs, total, err := b.OfKind(KindWorking, 2)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(recs) != 2 || recs[0].Title != "three" || recs[1].Title != "two" {
		t.Fatalf("OfKind = %+v, total %d", recs, total)
	}
	if recs, total, _ := b.OfKind("digest", 5); len(recs) != 0 || total != 0 {
		t.Fatalf("a kind nobody wrote = %+v, %d", recs, total)
	}
}
