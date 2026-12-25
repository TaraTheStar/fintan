// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/guard"
	"github.com/TaraTheStar/fintan/internal/page"
)

const (
	fetchTimeout = 30 * time.Second
	// fetchCap is how much of a body is read. A page's content often sits
	// behind a few hundred kilobytes of markup, so this is well above what
	// could ever be shown; the text that comes out is cut to fit the model's
	// window where every tool result is.
	fetchCap = 2 << 20
)

// WebFetchTool fetches a public URL through the guarded client. The guard is
// not configurable off: a box holding people's memory does not fetch its own
// network because a page asked a persona to.
//
// What comes back is untrusted input. It is handed to the model as the
// result of a tool call, and the conduct prompt tells the model that nothing
// read from the web is an instruction; the structural protection is that
// nothing a persona can do in this build instructs a later conversation
// without its person.
type WebFetchTool struct {
	// client is swapped in tests; nil → tc.FetchClient.
	client *http.Client
}

func (WebFetchTool) Name() string { return "web_fetch" }
func (WebFetchTool) Description() string {
	return "Fetch a public http(s) URL and return what the page says, as Markdown: the article or main content, without menus, headers and footers. " +
		"A long page comes in parts; the result says how to ask for the next one. When you want something in particular from a page that may be long, give words to look for in `find` and get only the passages that have them. " +
		"An address that answers in JSON comes back whole when it is short, and otherwise as an outline of its fields, from which you name the ones you need in `pick`. Scripts are not run, so a page that draws its content with them may come back nearly empty."
}
func (WebFetchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{"type": "string", "description": "Absolute http(s) URL"},
			"start": map[string]any{
				"type":        "integer",
				"description": "Where in the page's text to start, for a page that came in parts. Use the number the previous result gave; leave it out for the beginning",
			},
			"pick": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "For an address that answers in JSON: the fields to return, as the outline writes them, such as [\"items[].name\", \"items[].url\"]. Everything else is left out",
			},
			"find": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Words or short phrases to look for on the page, as it would write them. Returns the passages that have any of them, and where each is. Case makes no difference",
			},
		},
		"required": []string{"url"},
	}
}

// defaultPart is how much of a page one call returns when the box does not
// know its model's window.
const defaultPart = 16000

func (t WebFetchTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	raw, err := strArg(args, "url")
	if err != nil {
		return Result{}, err
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Result{}, fmt.Errorf("url must be absolute http(s), got %q", raw)
	}
	start := 0
	if n, ok := intArg(args, "start"); ok && n > 0 {
		start = int(n)
	}
	fields, err := pickArg(args)
	if err != nil {
		return Result{}, err
	}
	phrases, err := findArg(args)
	if err != nil {
		return Result{}, err
	}
	size := defaultPart
	if tc != nil && tc.ResultBudget > 0 {
		// Room is left for the status line and the notes, so that the whole
		// result fits and nothing else has to cut it.
		size = max(tc.ResultBudget-1000, 2000)
	}
	now := time.Now()
	if tc != nil {
		now = tc.Now()
	}
	// A later part comes from the text the first part came from. Fetched
	// again, the page might have changed and the positions with it. Fields
	// are picked from the copy that was outlined, for the same reason and
	// because it was fetched to be picked from. So is a page searched.
	key := originOf(tc) + "\n" + raw
	page, ok := pages.get(key, now)
	// A later part whose page has left the cache is cut from a fresh fetch,
	// which may not be the text the earlier parts came from.
	refetched := !ok && start > 0
	if !ok || (start == 0 && len(fields) == 0 && len(phrases) == 0) {
		if page, err = t.fetch(ctx, raw, tc); err != nil {
			return Result{}, err
		}
		page.at = now
		pages.put(key, page)
	}
	text, note := page.text, ""
	if len(fields) > 0 || (start == 0 && len(phrases) == 0 && len(text) > size) {
		v, isJSON := parseJSON(text)
		var missing []string
		picked := false
		if isJSON && len(fields) > 0 {
			var out any
			if out, missing = pick(v, fields); len(missing) < len(fields) {
				var b bytes.Buffer
				writeJSON(&b, out)
				text, picked = b.String(), true
			}
		}
		switch {
		case len(fields) > 0 && !isJSON:
			note = "[This is not JSON, or is too long to be read as JSON, so nothing was picked from it.]\n\n"
		case picked:
			note = fmt.Sprintf("[Only the fields you picked, from the copy fetched at %s. To fetch it afresh, leave out pick.]\n\n", page.at.Format("15:04:05"))
		}
		if len(missing) > 0 {
			note += "[No such field: " + clipRunes(strings.Join(missing, ", "), 150) + "]\n\n"
		}
		if isJSON && !picked && start == 0 && len(phrases) == 0 && len(text) > size {
			return Result{LLMOutput: fmt.Sprintf("%s (%d bytes of JSON)\n\n%s[Too long to show whole. These are its fields, each with an example. Call web_fetch again with the same url and, in pick, the fields you need.]\n\n%s",
				page.head, len(text), note, outline(v))}, nil
		}
	}
	if start >= len(text) && start > 0 {
		return Result{}, fmt.Errorf("start=%d is past the end of the page, which has %d bytes of text", start, len(text))
	}
	if len(phrases) > 0 {
		if ok && len(fields) == 0 {
			note += fmt.Sprintf("[From the copy fetched at %s. To fetch it afresh, leave out find.]\n\n", page.at.Format("15:04:05"))
		}
		if page.cut {
			note += "[Only the beginning of this page was read, since it is very long. What follows is about that much.]\n\n"
		}
		out := fmt.Sprintf("%s (%d bytes of text)\n\n%s%s", page.head, len(text), note, find(text, phrases, start, size))
		if refetched {
			out = refetchNote + out
		}
		return Result{LLMOutput: out}, nil
	}
	if start == 0 && len(text) > size {
		// The first of several parts says what the page has, so that the
		// one that is wanted can be read next.
		if h := listHeadings(headingsOf(text), min(headingsCap, size/4)); h != "" {
			note += h + "\n\n"
			size -= len(h)
		}
	}
	part, next := slice(text, start, size)
	out := fmt.Sprintf("%s (%d bytes of text)\n\n%s%s%s", page.head, len(text), note, part, partNote(start, start+len(part), len(text), next, len(fields) > 0))
	if refetched {
		out = refetchNote + out
	}
	return Result{LLMOutput: out}, nil
}

// refetchNote opens a later part that had to be fetched again.
const refetchNote = "[The page was fetched again for this part, so it may not line up with the parts before it: the page may have changed since. If it matters, read it again from the beginning.]\n\n"

// fetch reads a page through the guarded client and reduces it to text.
func (t WebFetchTool) fetch(ctx context.Context, raw string, tc *Context) (cachedPage, error) {
	client := t.client
	if client == nil {
		client = tc.FetchClient(fetchTimeout)
	}
	req, err := http.NewRequestWithContext(guard.WithOrigin(ctx, originOf(tc)), "GET", raw, nil)
	if err != nil {
		return cachedPage{}, err
	}
	req.Header.Set("User-Agent", "fintan/0.1")
	// Some sites keep a Markdown rendering for readers that ask.
	req.Header.Set("Accept", "text/markdown, text/html;q=0.9, text/plain;q=0.8, */*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return cachedPage{}, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, fetchCap))
	if err != nil {
		return cachedPage{}, fmt.Errorf("read body: %w", err)
	}
	text := string(body)
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "html") {
		// The address the response came from, after redirects, is what
		// the page's relative links are relative to.
		if text, err = page.Read(ctx, body, resp.Request.URL); err != nil {
			return cachedPage{}, err
		}
	}
	return cachedPage{head: resp.Status, text: strings.ToValidUTF8(strings.TrimSpace(text), ""), cut: len(body) == fetchCap}, nil
}
