// SPDX-License-Identifier: AGPL-3.0-or-later

package feed

import (
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestRealFeed reads a calendar somebody really publishes. It runs only
// when pointed at one:
//
//	FINTAN_TEST_ICS=https://calendar.example.org/public/basic.ics go test ./internal/feed -run RealFeed -v
func TestRealFeed(t *testing.T) {
	link := os.Getenv("FINTAN_TEST_ICS")
	if link == "" {
		t.Skip("FINTAN_TEST_ICS is not set")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(link)
	if err != nil {
		t.Fatal("the feed could not be fetched")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, %v", resp.StatusCode, err)
	}
	now := time.Now()
	began := time.Now()
	f, err := Parse(body, now.AddDate(0, 0, -30), now.AddDate(0, 0, 400), time.Local)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes, %d events in the span, read in %s; asks to be fetched every %s; truncated %v",
		len(body), len(f.Events), time.Since(began).Round(time.Millisecond), f.Every, f.Truncated)
	if len(f.Events) == 0 {
		t.Fatal("no events in the span")
	}
	for i, e := range f.Events {
		if i == 5 {
			break
		}
		t.Logf("  %s  all day %v  busy %v  zone %q  %q", e.Start.Format("2006-01-02 15:04 MST"), e.AllDay, e.Busy, e.TZ, e.Title)
	}
}
