// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// A question about a long page is usually answered in one or two places of
// it. Reading up to them costs the whole way there, so a page can be searched
// instead, and says at its beginning which headings it has.

const (
	// maxFinds is how many phrases one call may look for, and maxFind how
	// long one may be.
	maxFinds = 10
	maxFind  = 200
	// findCap is how many bytes of passages one search returns.
	findCap = 8000
	// aroundFind is how much is shown to each side of a match, where its
	// paragraph goes on for longer than that.
	aroundFind = 600
	// headingsCap is how long the list of a page's headings may be.
	headingsCap = 2000
	// looseBlock is the longest paragraph looked through for words that are
	// not together. In a longer one, that they are all there says little.
	looseBlock = 4000
)

// findArg reads the phrases a call looks for, sent as one string or a list.
func findArg(args map[string]any) ([]string, error) {
	var out []string
	switch v := args["find"].(type) {
	case nil:
	case string:
		if json.Unmarshal([]byte(v), &out) != nil {
			out = []string{v}
		}
	case []any:
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("argument %q must be a list of phrases", "find")
			}
			out = append(out, s)
		}
	default:
		return nil, fmt.Errorf("argument %q must be a list of phrases", "find")
	}
	out = slices.DeleteFunc(out, func(s string) bool { return strings.TrimSpace(s) == "" })
	if len(out) > maxFinds {
		return nil, fmt.Errorf("find has %d phrases, and one call may look for %d", len(out), maxFinds)
	}
	for _, s := range out {
		if len(s) > maxFind {
			return nil, fmt.Errorf("a phrase to find may be %d bytes long: look for a few words of it", maxFind)
		}
	}
	return out, nil
}

// passage is a stretch of a text, from its first byte to past its last.
type passage struct{ from, to int }

// between is what may stand between two words of a phrase: the line may end
// there, or a word be set in bold.
const between = "[\\s\\p{Z}*_`]+"

// matches returns where any of the phrases stands in text, in order. Case,
// line ends and emphasis make no difference.
func matches(text string, phrases []string) []passage {
	var alts []string
	for _, p := range phrases {
		words := strings.Fields(p)
		for i := range words {
			words[i] = regexp.QuoteMeta(words[i])
		}
		alts = append(alts, strings.Join(words, between))
	}
	re, err := regexp.Compile("(?i)" + strings.Join(alts, "|"))
	if err != nil {
		return nil
	}
	var out []passage
	for _, at := range re.FindAllStringIndex(text, -1) {
		out = append(out, passage{at[0], at[1]})
	}
	return out
}

// loose returns the paragraphs that hold every word of one of the phrases,
// each as where the first of its words stands.
func loose(text string, phrases []string) []passage {
	var out []passage
	for _, p := range phrases {
		var words []*regexp.Regexp
		for _, w := range strings.Fields(p) {
			if re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(w)); err == nil {
				words = append(words, re)
			}
		}
		if len(words) < 2 {
			continue // alone, it was looked for already
		}
		for from := 0; from < len(text); {
			to := len(text)
			if n := strings.Index(text[from:], "\n\n"); n >= 0 {
				to = from + n
			}
			if to-from <= looseBlock {
				first := passage{-1, -1}
				for _, re := range words {
					at := re.FindStringIndex(text[from:to])
					if at == nil {
						first.from = -1
						break
					}
					if first.from < 0 || from+at[0] < first.from {
						first = passage{from + at[0], from + at[1]}
					}
				}
				if first.from >= 0 {
					out = append(out, first)
				}
			}
			from = to + 2
		}
	}
	slices.SortFunc(out, func(a, b passage) int { return a.from - b.from })
	return slices.Compact(out)
}

// around widens a match to the paragraph it is in, or to aroundFind bytes on
// a side where that is longer. A heading brings what follows it.
func around(text string, m passage) passage {
	low, high := max(0, m.from-aroundFind), min(len(text), m.to+aroundFind)
	from, to := low, high
	if n := strings.LastIndex(text[low:m.from], "\n\n"); n >= 0 {
		from = low + n + 2
	} else if low > 0 {
		from = breakAfter(text, low, m.from)
	}
	para := m.to
	if text[from] == '#' {
		if n := strings.Index(text[m.to:high], "\n\n"); n >= 0 {
			para = m.to + n + 2
		}
	}
	if n := strings.Index(text[para:high], "\n\n"); n >= 0 {
		to = para + n
	} else if high < len(text) {
		to = breakBefore(text, m.to, high)
	}
	return passage{from, to}
}

// breakAfter is the first place from low on, and before end, where a line or
// a word begins. Without one it is where a character does.
func breakAfter(text string, low, end int) int {
	for _, sep := range []string{"\n", " "} {
		if n := strings.Index(text[low:end], sep); n >= 0 {
			return low + n + 1
		}
	}
	for low < end && !utf8.RuneStart(text[low]) {
		low++
	}
	return low
}

// breakBefore is the last place up to high, and past begin, where a line or a
// word ends. Without one it is where a character does.
func breakBefore(text string, begin, high int) int {
	for _, sep := range []string{"\n", " "} {
		if n := strings.LastIndex(text[begin:high], sep); n >= 0 {
			return begin + n
		}
	}
	for high > begin && !utf8.RuneStart(text[high]) {
		high--
	}
	return high
}

// find returns the passages of text, from start on, that hold one of the
// phrases, in at most size bytes with what is said about them.
func find(text string, phrases []string, start, size int) string {
	named := "“" + clipRunes(strings.Join(phrases, "” or “"), 200) + "”"
	size = min(size, findCap)
	marks := headingsOf(text)
	at := matches(text, phrases)
	how := "have " + named
	if len(at) == 0 {
		at = loose(text, phrases)
		how = "have all the words of " + named + ", though not together"
	}
	all := len(at)
	at = slices.DeleteFunc(at, func(m passage) bool { return m.from < start })
	if len(at) == 0 {
		if all > 0 {
			return fmt.Sprintf("[Nothing from start=%d on has %s. It is found %d times before that.]", start, named, all)
		}
		said := "[Nothing on this page has " + named + ". Try fewer or other words, or leave out find to read the page.]"
		if h := listHeadings(marks, min(headingsCap, size/2)); h != "" {
			said += "\n\n" + h
		}
		return said
	}

	var b strings.Builder
	shown, end, last := 0, -1, 0
	for i, m := range at {
		// One that stands in what was already shown needs no more said.
		if m.to <= end {
			shown++
			continue
		}
		p := around(text, m)
		p.from = max(p.from, end)
		head := fmt.Sprintf("\n\n--- start=%d", p.from)
		if h := marks.above(p.from); h != "" {
			head += ", under “" + clipRunes(h, 80) + "”"
		}
		head += "\n\n"
		if i > 0 && b.Len()+len(head)+p.to-p.from > size {
			break
		}
		b.WriteString(head + strings.TrimSpace(text[p.from:p.to]))
		shown, end, last = shown+1, p.to, m.from
	}
	said := fmt.Sprintf("[%d places %s. To read on from one, call web_fetch again with the same url and its start, without find.]", len(at), how)
	if len(at) == 1 {
		said = fmt.Sprintf("[1 place %s. To read on from it, call web_fetch again with the same url and its start, without find.]", strings.Replace(how, "have", "has", 1))
	}
	if shown < len(at) {
		next := at[shown].from
		if next <= last {
			next = last + 1
		}
		fmt.Fprintf(&b, "\n\n[%d more places follow. For them, call web_fetch again with the same url and find, and start=%d; or look for something narrower.]", len(at)-shown, next)
	}
	return said + b.String()
}

// heading is one of a page's headings and where it stands.
type heading struct {
	at    int
	level int
	text  string
}

type headings []heading

// headingsOf lists the headings of a Markdown text. A line that begins the
// same way inside a block of code is a comment there.
func headingsOf(text string) headings {
	var out headings
	at, fence := 0, ""
	for line := range strings.Lines(text) {
		s := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(s, fence) {
				fence = ""
			}
		case strings.HasPrefix(s, "```"), strings.HasPrefix(s, "~~~"):
			fence = s[:3]
		case strings.HasPrefix(line, "#"):
			level := len(line) - len(strings.TrimLeft(line, "#"))
			if name := strings.TrimSpace(line[level:]); level <= 6 && name != "" && (line[level] == ' ' || line[level] == '\t') {
				out = append(out, heading{at, level, name})
			}
		}
		at += len(line)
	}
	return out
}

// above is the heading that a place in the text stands under.
func (h headings) above(at int) string {
	n, _ := slices.BinarySearchFunc(h, at, func(h heading, at int) int { return h.at - at })
	if n == 0 {
		return ""
	}
	return h[n-1].text
}

// listHeadings writes the headings with where each stands, in at most size
// bytes. The deepest go first when there are too many, so that what is left
// still spans the page.
func listHeadings(h headings, size int) string {
	const intro = "[The page's headings, each with the start to read it from:]"
	for deepest := 6; deepest > 0; deepest-- {
		var b strings.Builder
		b.WriteString(intro)
		for _, e := range h {
			if e.level <= deepest {
				fmt.Fprintf(&b, "\n%s%s (start=%d)", strings.Repeat("  ", e.level-1), clipRunes(e.text, 80), e.at)
			}
		}
		if b.Len() > len(intro) && b.Len() <= size {
			return b.String()
		}
	}
	return ""
}
