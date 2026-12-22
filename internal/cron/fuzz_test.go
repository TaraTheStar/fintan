// SPDX-License-Identifier: AGPL-3.0-or-later

package cron

import (
	"testing"
	"time"
)

// An expression a person wrote is parsed and then run forward. Whatever it
// says, the next time it gives is after the time asked from, or none.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"* * * * *", "*/15 9-17 * * mon-fri", "0 0 31 2 *", "30 2 * * *", "0 0 1,15 jan,jul sun", "60 * * * *", "", "-1 * * * *", "*/0 * * * *"} {
		f.Add(s)
	}
	from := time.Date(2026, 3, 8, 1, 30, 0, 0, time.UTC)
	toronto, _ := time.LoadLocation("America/Toronto")
	f.Fuzz(func(t *testing.T, s string) {
		e, err := Parse(s)
		if err != nil {
			return
		}
		for _, at := range []time.Time{from, from.In(toronto)} {
			if next := e.Next(at); !next.IsZero() && !next.After(at) {
				t.Fatalf("%q: next after %v is %v", s, at, next)
			}
		}
	})
}
