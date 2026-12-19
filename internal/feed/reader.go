// SPDX-License-Identifier: AGPL-3.0-or-later

package feed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/TaraTheStar/fintan/internal/apart"
)

const readerName = "fintan-read-calendar"

// feedCap is more than MaxEvents of the longest events come to.
const feedCap = 64 << 20

// readerTime is how long a calendar is given.
var readerTime = 30 * time.Second

// ErrTangled is a file that asks for more work than any calendar is worth.
var ErrTangled = errors.New("the calendar is too large or too tangled to read")

// span is what a file is read for, on a line of its own before it.
type span struct {
	From, To time.Time
	Local    string
}

type answer struct {
	Feed Feed
	// Not says the file is not a calendar.
	Not bool
}

func init() {
	apart.Handle(readerName, func(in io.Reader, out io.Writer) error {
		r := bufio.NewReader(in)
		first, err := r.ReadBytes('\n')
		if err != nil {
			return err
		}
		var s span
		if err := json.Unmarshal(first, &s); err != nil {
			return err
		}
		local, err := time.LoadLocation(s.Local)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		f, err := Parse(body, s.From.In(local), s.To.In(local), local)
		if err != nil && !errors.Is(err, ErrNotCalendar) {
			return err
		}
		return json.NewEncoder(out).Encode(answer{Feed: f, Not: err != nil})
	})
}

// Read is Parse in a process apart.
func Read(ctx context.Context, body []byte, from, to time.Time, local *time.Location) (Feed, error) {
	if local == nil {
		local = time.UTC
	}
	head, err := json.Marshal(span{From: from, To: to, Local: local.String()})
	if err != nil {
		return Feed{}, err
	}
	in := io.MultiReader(bytes.NewReader(append(head, '\n')), bytes.NewReader(body))
	out, err := apart.Do(ctx, readerName, in, readerTime, feedCap)
	// Stopped because whoever asked stopped waiting, it was not given up
	// on: nothing is known about the file.
	if cerr := ctx.Err(); err != nil && cerr != nil {
		return Feed{}, cerr
	}
	if errors.Is(err, apart.ErrGivenUp) {
		return Feed{}, ErrTangled
	}
	if err != nil {
		return Feed{}, err
	}
	var a answer
	if err := json.Unmarshal(out, &a); err != nil {
		return Feed{}, ErrTangled
	}
	if a.Not {
		return Feed{}, ErrNotCalendar
	}
	return a.Feed, nil
}
