// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// slice returns the part of text that starts at start and fits in size
// bytes, and where the next part starts, or zero when this was the last.
// A part ends at a paragraph where it can, then at a line, so that a list
// or a sentence is not cut in two.
func slice(text string, start, size int) (part string, next int) {
	if start >= len(text) {
		return "", 0
	}
	rest := text[start:]
	if len(rest) <= size {
		return rest, 0
	}
	cut := size
	if at := strings.LastIndex(rest[:size], "\n\n"); at > size/2 {
		cut = at
	} else if at := strings.LastIndex(rest[:size], "\n"); at > size/2 {
		cut = at
	} else {
		// No break to use: at least do not split a character.
		for cut > 0 && !utf8Start(rest[cut]) {
			cut--
		}
		if cut == 0 {
			// Not text, and the next part has to start further on.
			cut = size
		}
	}
	return rest[:cut], start + cut
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// pageCache holds pages lately read, so that asking for the next part of
// one reads the same text the first part came from and does not fetch it
// again. It is keyed by who asked as well as by address: nothing one
// conversation fetched is served to another.
type pageCache struct {
	mu    sync.Mutex
	pages map[string]cachedPage
}

type cachedPage struct {
	head string
	text string
	at   time.Time
	// cut says the page was longer than what is read of one.
	cut bool
}

const (
	pageTTL  = 15 * time.Minute
	maxPages = 32
)

var pages = &pageCache{pages: map[string]cachedPage{}}

func (c *pageCache) get(key string, now time.Time) (cachedPage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pages[key]
	if !ok || now.Sub(p.at) > pageTTL {
		delete(c.pages, key)
		return cachedPage{}, false
	}
	return p, true
}

func (c *pageCache) put(key string, p cachedPage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, old := range c.pages {
		if p.at.Sub(old.at) > pageTTL {
			delete(c.pages, k)
		}
	}
	// Full of fresh pages: drop the oldest.
	for len(c.pages) >= maxPages {
		oldest, when := "", p.at
		for k, old := range c.pages {
			if !old.at.After(when) {
				oldest, when = k, old.at
			}
		}
		if oldest == "" {
			break
		}
		delete(c.pages, oldest)
	}
	c.pages[key] = p
}

// partNote says which part of a page a result is and how to get the next.
//
// It also says that a part will not stay. A long read fills the window, and
// what makes room is blanking the oldest tool results, so the model that
// reads to the end holds only the last few parts. What it wrote itself is
// kept, and only it knows what the reading is for.
func partNote(start, end, total, next int, picked bool) string {
	if start == 0 && next == 0 {
		return ""
	}
	if next == 0 {
		return fmt.Sprintf("\n\n[End of the page: bytes %d to %d of %d.]", start, end, total)
	}
	same := "url"
	if picked {
		same = "url and pick"
	}
	return fmt.Sprintf("\n\n[Part of the page: bytes %d to %d of %d. For what follows, call web_fetch again with the same %s and start=%d; for something in particular, with find. Earlier parts may be cleared from your context as you read on, so before fetching the next, write down in your own words whatever you will need from this one.]", start, end, total, same, next)
}
