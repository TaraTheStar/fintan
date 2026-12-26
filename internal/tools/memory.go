// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/bank"
)

// The two memory tools are the model's whole reach into memory, and both go
// through the conversation's bank set, never a bare database handle. What
// that buys is the property banks exist for: a conversation recalls exactly
// what its persona binds and captures into exactly one bank, with no query
// anywhere that could span the wall between personas or between people.
//
// Both tools are also careful to make the *absence* of memory legible rather
// than silent. A session with no binding must read as "I have no memory here",
// never as "I looked and found nothing" — an agent that cannot tell memoryless
// from disconnected will confidently invent continuity.

// RememberTool presses a record into the session's write bank.
type RememberTool struct{}

func (RememberTool) Name() string { return "remember" }
func (RememberTool) Description() string {
	return "Save a fact to memory so it survives this conversation. Use for things worth keeping: decisions, preferences, findings. " +
		"With kind \"working\", save something you found out by doing the work, about a tool, a site or a method: " +
		"its title is then shown to you at the start of every later turn, so make the title the finding itself."
}
func (RememberTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string", "description": "One-line summary"},
			"body":  map[string]any{"type": "string", "description": "The full fact"},
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{"note", bank.KindWorking},
				"description": fmt.Sprintf("note (default) for what you know about your person and what was decided; working for what you learned about how things work, whose title may be up to %d bytes", MaxWorkingTitle),
			},
		},
		"required": []string{"title"},
	}
}

func (RememberTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	title, err := strArg(args, "title")
	if err != nil {
		return Result{}, err
	}
	body, _ := args["body"].(string)
	// A record is read back into later conversations, so its size is paid
	// again each time. One that is too large is refused rather than cut:
	// half a fact, silently, is worse than being asked to say it shorter.
	if len(title) > MaxMemoryTitle || len(body) > MaxMemoryBody {
		return Result{LLMOutput: fmt.Sprintf("Not saved: that is too long to remember (title up to %d bytes, body up to %d). Say it more briefly.", MaxMemoryTitle, MaxMemoryBody)}, nil
	}
	kind, _ := args["kind"].(string)
	switch kind {
	case "":
		kind = "note"
	case "note":
	case bank.KindWorking:
		// These titles ride every later turn, so each is held shorter than
		// a title that is only ever found by searching.
		if len(title) > MaxWorkingTitle {
			return Result{LLMOutput: fmt.Sprintf("Not saved: the title of a working note is shown to you every turn and may be up to %d bytes. Put the finding in fewer words and the rest in the body.", MaxWorkingTitle)}, nil
		}
	default:
		return Result{}, fmt.Errorf("kind must be \"note\" or %q, not %q", bank.KindWorking, kind)
	}
	if tc == nil || !tc.Banks.CanWrite() {
		// Not an error: a conversation with nowhere to write is a designed
		// state. Say so plainly so the model stops trying rather than
		// retrying.
		return Result{LLMOutput: "This session has no memory to write to; nothing was kept."}, nil
	}
	id, err := tc.Banks.Add(bank.Record{
		Kind:          kind,
		Title:         title,
		Body:          body,
		OriginSession: tc.Origin,
	})
	if err != nil {
		return Result{}, fmt.Errorf("keep a record: %w", err)
	}
	// The answer does not name the store. The model has one memory to write
	// to and no use for what it is called on disk.
	return Result{LLMOutput: fmt.Sprintf("Saved (record %d).", id)}, nil
}

// The bounds on one remembered record.
const (
	MaxMemoryTitle = 200
	MaxMemoryBody  = 4000
	// MaxWorkingTitle bounds the title of a working note, which is the part
	// of it listed to its persona on every turn.
	MaxWorkingTitle = 100
)

// RecallTool searches every bank this session may read.
type RecallTool struct{}

func (RecallTool) Name() string { return "recall" }
func (RecallTool) Description() string {
	return "Search memory for previously recorded facts. Returns the best matches, or with order \"newest\" the most recent matches."
}
func (RecallTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "What to search for"},
			"limit": map[string]any{"type": "integer", "description": "Max results (default 10)"},
			"order": map[string]any{
				"type":        "string",
				"enum":        []string{"relevance", "newest"},
				"description": "relevance (default) ranks the best matches first; newest returns matches most-recent first, for finding the latest of a series of records",
			},
		},
		"required": []string{"query"},
	}
}

// maxRecall bounds how many records one recall returns.
const maxRecall = 50

// recallWhole is about how many bytes of bodies one recall returns whole. A
// body is only ever read through here, so the first is never shortened; the
// bound is there because a broad search can match fifty of them.
const recallWhole = 8 * 1024

// maxExcerpt bounds a shortened body, in runes.
const maxExcerpt = 240

func (RecallTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	query, err := strArg(args, "query")
	if err != nil {
		return Result{}, err
	}
	limit := 10
	if f, ok := args["limit"].(float64); ok && f > 0 {
		// Capped, so one call cannot pull a whole memory into the context.
		limit = int(min(f, maxRecall))
	}
	if tc == nil || !tc.Banks.CanRead() {
		return Result{LLMOutput: "This session has no memory bound; there is nothing to search."}, nil
	}
	var records []bank.Record
	switch order, _ := args["order"].(string); order {
	case "", "relevance":
		records, err = tc.Banks.Recall(query, limit)
	case "newest":
		records, err = tc.Banks.RecallNewest(query, limit)
	default:
		return Result{}, fmt.Errorf("order must be \"relevance\" or \"newest\", not %q", order)
	}
	if err != nil {
		return Result{}, fmt.Errorf("search memory: %w", err)
	}
	// A query is matched on every word, and one asked as a question has words
	// no record would. "Nothing" there reads as there being no such memory.
	partial := len(records) == 0
	if partial {
		if records, err = tc.Banks.RecallAny(query, limit); err != nil {
			return Result{}, fmt.Errorf("search memory: %w", err)
		}
	}
	if len(records) == 0 {
		return Result{LLMOutput: "Nothing in memory matches."}, nil
	}
	// Name the bank on each line only when more than one is readable. With a
	// single bank it is noise on every result; with several it is the
	// difference between two facts the model must not conflate.
	label := len(tc.Banks.Readable()) > 1
	// Numbered only where the persona may ask for the record to go. Two
	// banks count apart, so a number on a line of "about me" would name
	// some other record of the persona's own.
	own := tc.Banks.Writable()
	room := recallWhole
	if tc.ResultBudget > 0 {
		// Half, since the titles need space too, and a result over the
		// budget has its end cut off, where the line about shortening is.
		room = min(room, tc.ResultBudget/2)
	}
	shortened := 0
	var b strings.Builder
	if partial {
		b.WriteString("Nothing in memory has all of those words. These have some of them, best match first, and may be about something else:\n")
	}
	for i, r := range records {
		fmt.Fprintf(&b, "[%s] %s (", kindLabel(r.Kind), r.Title)
		if own != "" && r.Bank == own {
			fmt.Fprintf(&b, "#%d, ", r.ID)
		}
		b.WriteString(r.CreatedAt.In(time.Local).Format("2006-01-02"))
		if label {
			fmt.Fprintf(&b, ", %s", r.Bank)
		}
		b.WriteString(")\n")
		if r.Body != "" {
			body := r.Body
			if i > 0 && len(body) > room {
				if short := excerpt(body); short != body {
					body = short
					shortened++
				}
			}
			room -= len(body)
			fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(body, "\n", "\n  "))
		}
		if r.URL != "" {
			fmt.Fprintf(&b, "  %s\n", r.URL)
		}
	}
	if shortened > 0 {
		fmt.Fprintf(&b, "\n%d of these are shortened, each ending in \"… (shortened)\". To read one whole, recall the words of its title with limit 1.\n", shortened)
	}
	return Result{LLMOutput: b.String()}, nil
}

// kindLabel names a record's kind as the recall line shows it: a note, a
// working note, or whatever else is stored, since the bank is the authority
// on what kinds exist.
func kindLabel(kind string) string {
	return kind
}

// excerpt is the start of a body, three lines at most, marked where it was
// cut. A body that short already comes back as it is.
func excerpt(s string) string {
	short := s
	if lines := strings.SplitN(s, "\n", 4); len(lines) > 3 {
		short = strings.Join(lines[:3], "\n")
	}
	if r := []rune(short); len(r) > maxExcerpt {
		short = string(r[:maxExcerpt])
	}
	if short == s {
		return s
	}
	return short + "… (shortened)"
}
