// SPDX-License-Identifier: AGPL-3.0-or-later

package page

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/apart"
)

const readerName = "fintan-read-page"

// textCap is how much text is taken from a page. Text is shorter than the
// markup it came from, unless the markup is hostile.
const textCap = 4 << 20

// readerTime is how long a page is given.
var readerTime = 20 * time.Second

// ErrUnreadable is a page no text could be made of.
var ErrUnreadable = errors.New("the page was fetched, and no text could be made of it: it is too large or too tangled")

func init() {
	// An address on a line of its own, and then the page.
	apart.Handle(readerName, func(in io.Reader, out io.Writer) error {
		r := bufio.NewReader(in)
		first, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		at, err := url.Parse(strings.TrimSuffix(first, "\n"))
		if err != nil {
			return err
		}
		body, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, readPage(body, at))
		return err
	})
}

// Read turns a fetched HTML page into the Markdown of what it says, in a
// process apart. at is the address it came from, which its relative links
// are relative to.
func Read(ctx context.Context, body []byte, at *url.URL) (string, error) {
	in := io.MultiReader(strings.NewReader(at.String()+"\n"), bytes.NewReader(body))
	text, err := apart.Do(ctx, readerName, in, readerTime, textCap)
	if errors.Is(err, apart.ErrGivenUp) {
		err = ErrUnreadable
	}
	return string(text), err
}
