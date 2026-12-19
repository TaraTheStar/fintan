// SPDX-License-Identifier: AGPL-3.0-or-later

package bank

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// These are the tests the whole design exists for. Everything else in this
// package is search mechanics that would be fine in a shared library; what
// follows is the partition itself, and each case is one way it could quietly
// stop holding.

// The founding rule: nothing is retrievable by default. A
// session that bound no bank must not read one, and — the part that actually
// bites — must not *write* one either, because a capture that silently lands
// somewhere is how content crosses a wall.
func TestUnboundSessionHasNoMemory(t *testing.T) {
	for _, s := range []*Set{nil, {}} {
		if s.CanRead() || s.CanWrite() {
			t.Errorf("empty set reports read=%v write=%v, want both false", s.CanRead(), s.CanWrite())
		}
		if _, err := s.Add(Record{Title: "should not land"}); !errors.Is(err, ErrNoWriteBank) {
			t.Errorf("Add on an unbound set = %v, want ErrNoWriteBank", err)
		}
		got, err := s.Recall("anything", 10)
		if err != nil || got != nil {
			t.Errorf("Recall on an unbound set = %v, %v; want nil, nil", got, err)
		}
		if n, err := s.Count(); err != nil || n != 0 {
			t.Errorf("Count on an unbound set = %d, %v; want 0, nil", n, err)
		}
	}
}

// A bank absent from the read set is not searched, however good a match it
// holds. This is the leak the whole file-per-bank shape exists to prevent, and
// it is worth an explicit test because every plausible regression — a merged
// index, a registry-wide scan, a forgotten filter — shows up here first.
func TestRecallNeverReachesAnUnboundBank(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry(dir)
	t.Cleanup(func() { reg.Close() })

	work, err := reg.Get("work")
	if err != nil {
		t.Fatal(err)
	}
	home, err := reg.Get("home")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := work.Add(Record{Title: "quarterly plan", Body: "the secret roadmap"}); err != nil {
		t.Fatal(err)
	}
	if _, err := home.Add(Record{Title: "quarterly plan", Body: "the other secret roadmap"}); err != nil {
		t.Fatal(err)
	}

	// A session bound only to home searches a term both banks match.
	set, err := reg.Set([]string{"home"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	got, err := set.Recall("quarterly", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("recall crossed the wall: %d hits, want 1", len(got))
	}
	if got[0].Bank != "home" {
		t.Errorf("hit came from bank %q, want home", got[0].Bank)
	}
	// And the count agrees — a total that included work would announce the
	// existence of a context this session was never granted.
	if n, err := set.Count(); err != nil || n != 1 {
		t.Errorf("count = %d, %v; want 1 record, the one readable bank's", n, err)
	}
}

// Read-many is a fan-out: several readable banks all answer, and results carry
// which bank they came from so nothing downstream has to guess.
func TestRecallFansOutAcrossReadableBanks(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home", "shared"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	shared, err := reg.Get("shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shared.Add(Record{Title: "the bins go out on tuesday"}); err != nil {
		t.Fatal(err)
	}
	if _, err := set.Add(Record{Title: "tuesday is deploy day"}); err != nil {
		t.Fatal(err)
	}

	got, err := set.Recall("tuesday", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("fan-out returned %d hits, want 2", len(got))
	}
	banks := map[string]bool{got[0].Bank: true, got[1].Bank: true}
	if !banks["home"] || !banks["shared"] {
		t.Errorf("hits came from %v, want one from each readable bank", banks)
	}
}

// Capture goes to the write bank and only the write bank, whatever else is
// readable. Ambient capture never consults a classifier, so
// the one thing that decides where a fact lands is the binding.
func TestAddLandsOnlyInTheWriteBank(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home", "shared"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Add(Record{Title: "a private fact"}); err != nil {
		t.Fatal(err)
	}
	shared, err := reg.Get("shared")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := shared.Count(); err != nil || n != 0 {
		t.Errorf("shared bank holds %d records, want 0 — capture must never land in a read-only bank", n)
	}
	home, err := reg.Get("home")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := home.Count(); err != nil || n != 1 {
		t.Errorf("write bank holds %d records, want 1", n)
	}
}

// A read-only session (readable banks, no write target) recalls but cannot
// capture. Distinguishing this from "no memory at all" is what lets a caller
// tell the model something true about its situation.
func TestReadOnlySetRecallsButCannotAdd(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	b, err := reg.Get("shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(Record{Title: "household fact"}); err != nil {
		t.Fatal(err)
	}
	set, err := reg.Set([]string{"shared"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !set.CanRead() || set.CanWrite() {
		t.Fatalf("read-only set: read=%v write=%v", set.CanRead(), set.CanWrite())
	}
	got, err := set.Recall("household", 10)
	if err != nil || len(got) != 1 {
		t.Errorf("recall = %+v, %v; want the one readable record", got, err)
	}
	if _, err := set.Add(Record{Title: "nope"}); !errors.Is(err, ErrNoWriteBank) {
		t.Errorf("Add = %v, want ErrNoWriteBank", err)
	}
}

// Declaring a write bank implies reading it, so the common single-bank binding
// names its bank once and can still recall what it just remembered.
func TestWriteBankIsImplicitlyReadable(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set(nil, "home")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Add(Record{Title: "remembered just now"}); err != nil {
		t.Fatal(err)
	}
	got, err := set.Recall("remembered", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("recall of own write bank = %+v, %v", got, err)
	}
	if names := set.Readable(); len(names) != 1 || names[0] != "home" {
		t.Errorf("readable = %v, want [home]", names)
	}
}

// A bank name becomes a filename, so it must never be able to become a path.
// The rule is narrow by construction rather than by a list of blocked cases;
// these are the cases that would matter if it were not.
func TestValidNameRejectsPathsAndSurprises(t *testing.T) {
	bad := []string{
		"", "..", "../escape", "/etc/passwd", "a/b", `a\b`,
		"Work", "hello world", "-leading", "_leading", "main-wal", "main-shm",
		"thisnameisfartoolongtobeabankandshouldberejected",
	}
	for _, name := range bad {
		if err := ValidName(name); err == nil {
			t.Errorf("ValidName(%q) = nil, want an error", name)
		}
	}
	for _, name := range []string{"main", "home", "work-2", "a_b", "x1"} {
		if err := ValidName(name); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", name, err)
		}
	}
}

// A rejected name must not have created a file on the way to being rejected.
func TestRegistryRefusesTraversalWithoutTouchingDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "banks")
	reg := NewRegistry(dir)
	t.Cleanup(func() { reg.Close() })

	if _, err := reg.Get("../escape"); err == nil {
		t.Fatal("Get(\"../escape\") succeeded, want a rejection")
	}
	names, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 0 {
		t.Errorf("registry lists %v after a rejected open, want nothing", names)
	}
}

// Two bindings naming one bank share a single handle, so the two writers
// serialize through one connection pool instead of racing two.
func TestRegistrySharesOneHandlePerBank(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	a, err := reg.Get("main")
	if err != nil {
		t.Fatal(err)
	}
	b, err := reg.Get("main")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Error("two Gets of one bank returned different handles")
	}
}

// Narrow scopes a recall down to a subset of the bound read set — a peer
// searching only the context-neutral bank. The result
// reads exactly the named banks and nothing else.
func TestNarrowToSubsetOfReadSet(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home", "shared", "tech"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	narrowed, err := set.Narrow([]string{"tech", "shared"})
	if err != nil {
		t.Fatalf("Narrow to a subset failed: %v", err)
	}
	got := narrowed.Readable()
	if len(got) != 2 || got[0] != "tech" || got[1] != "shared" {
		t.Errorf("narrowed read set = %v, want [tech shared] in order", got)
	}
}

// A narrowing is the one field that must never widen: a bank outside the bound
// read set is an error, not a silent addition. This is
// the containment property — a peer cannot reach a bank its bind did not grant
// by naming it in a filter.
func TestNarrowRejectsABankOutsideTheReadSet(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Narrow([]string{"home", "secret"}); err == nil {
		t.Fatal("Narrow admitted a bank outside the read set — a filter widened the binding")
	} else if !strings.Contains(err.Error(), "secret") {
		t.Errorf("error did not name the offending bank: %v", err)
	}
}

// A narrowed set is read-only whatever the original wrote: scoping a search
// down should never hand it a capture target.
func TestNarrowedSetCannotWrite(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home", "shared"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	narrowed, err := set.Narrow([]string{"home"})
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.CanWrite() {
		t.Error("a narrowed set carried a write bank — a scoped recall must never capture")
	}
	if _, err := narrowed.Add(Record{Title: "should not land"}); err != ErrNoWriteBank {
		t.Errorf("narrowed Add err = %v, want ErrNoWriteBank", err)
	}
}

// A repeated bank collapses to one, so a filter naming the same bank twice does
// not search it twice and double its hits.
func TestNarrowDedupesRepeats(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"home"}, "home")
	if err != nil {
		t.Fatal(err)
	}
	narrowed, err := set.Narrow([]string{"home", "home"})
	if err != nil {
		t.Fatal(err)
	}
	if got := narrowed.Readable(); len(got) != 1 {
		t.Errorf("narrowed read set = %v, want a single deduped [home]", got)
	}
}

// A task's ledger is a series of near-identical records under one prefix, and
// the one it needs is the latest. Relevance ranking cannot find it: every
// record matches the prefix equally, bm25 then prefers the shortest, and a
// newer record that says more falls out of the candidate fetch altogether.
// RecallNewest must return it regardless of how many came before.
func TestRecallNewestFindsTheLatestOfASeries(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })

	set, err := reg.Set([]string{"watch"}, "watch")
	if err != nil {
		t.Fatal(err)
	}
	for range 60 {
		if _, err := set.Add(Record{Title: "ci: earlier", Body: "ci: all green"}); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := set.Add(Record{Title: "ci: today", Body: "ci: one repository red since this morning, raised"})
	if err != nil {
		t.Fatal(err)
	}

	got, err := set.RecallNewest("ci:", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != latest {
		t.Fatalf("RecallNewest = %v, want only record %d", got, latest)
	}

	if none, err := (*Set)(nil).RecallNewest("ci:", 1); err != nil || none != nil {
		t.Errorf("RecallNewest on an unbound set = %v, %v; want nil, nil", none, err)
	}
}
