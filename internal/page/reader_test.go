// SPDX-License-Identifier: AGPL-3.0-or-later

package page

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/apart"
)

func TestReadReadsAPageAsReadPageDoes(t *testing.T) {
	at, _ := url.Parse("https://example.com/a/")
	page := []byte(`<html><head><title>Kiln</title></head><body><main><h1>Kiln</h1><p>Cone 6. <a href="b">More</a></p></main></body></html>`)
	got, err := Read(context.Background(), page, at)
	if err != nil {
		t.Fatal(err)
	}
	if want := readPage(page, at); got != want || !strings.Contains(got, "Cone 6") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A cell that says it covers a billion columns is one cell.
func TestATableCellCoversNoMoreThanIsWorthWriting(t *testing.T) {
	for _, span := range []string{"999999999", "99999999999999999999", "-4", "x"} {
		got := readPage([]byte(`<main><table><tr><th>one</th><th>two</th></tr><tr><td colspan="`+span+`" rowspan="`+span+`">kiln</td></tr></table></main>`), nil)
		if !strings.Contains(got, "kiln") || len(got) > 20000 {
			t.Errorf("span %s: %d bytes", span, len(got))
		}
	}
}

func TestAPageThatTakesTooLongIsGivenUp(t *testing.T) {
	old := readerTime
	readerTime = 500 * time.Millisecond
	defer func() { readerTime = old }()
	at, _ := url.Parse("https://example.com/")
	start := time.Now()
	_, err := Read(context.Background(), []byte("<main>"+strings.Repeat("[", 2<<20)), at)
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("given up after %v", took)
	}
}

// The limit is the kernel's, and the race detector cannot run under it, so
// `make test` runs this one apart.
func TestAPageThatTakesTooMuchMemoryIsGivenUp(t *testing.T) {
	if apart.RaceDetector {
		t.Skip("needs a build without the race detector")
	}
	at, _ := url.Parse("https://example.com/")
	cell := `<td colspan=30 rowspan=100>x`
	_, err := Read(context.Background(), []byte("<main><table>"+strings.Repeat("<tr>"+strings.Repeat(cell, 200), 300)), at)
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}
