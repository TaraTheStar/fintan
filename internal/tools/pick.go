// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// A service that answers in JSON sends every field it has, and a question
// needs a few of them. A long answer is therefore shown as an outline, and
// the model names the fields it wants from the copy already fetched.

const (
	// maxPicks is how many fields one call may name.
	maxPicks = 50
	// outlineCap is how long an outline may be. It is small beside what a
	// round of results may hold, so that several fetched at once all fit.
	outlineCap = 3000
	// outlineKeys is how many fields of one object an outline names. An
	// object with more is usually a table keyed by name.
	outlineKeys = 60
	// outlineSample is how many values at one path are looked through for
	// the fields they have and for an example.
	outlineSample = 50
)

// parseJSON reads text as one JSON object or list. Numbers keep the digits
// they were written with, since an id can be longer than a float holds.
func parseJSON(text string) (any, bool) {
	text = strings.TrimPrefix(text, "\ufeff")
	if text == "" || (text[0] != '{' && text[0] != '[') {
		return nil, false
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

// pickArg reads the fields a call asked for. A model sometimes sends a list
// as one string.
func pickArg(args map[string]any) ([]string, error) {
	var out []string
	switch v := args["pick"].(type) {
	case nil:
	case string:
		if json.Unmarshal([]byte(v), &out) != nil {
			out = strings.Split(v, ",")
		}
	case []any:
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("argument %q must be a list of field names", "pick")
			}
			out = append(out, s)
		}
	default:
		return nil, fmt.Errorf("argument %q must be a list of field names", "pick")
	}
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	out = slices.DeleteFunc(out, func(s string) bool { return s == "" })
	if len(out) > maxPicks {
		return nil, fmt.Errorf("pick names %d fields, and one call may name %d. Name an object to have all of it", len(out), maxPicks)
	}
	return out, nil
}

// wanted is what is left to follow of the path numbered n.
type wanted struct {
	rest string
	n    int
}

// pick returns v with only the fields at the given paths, in the shape v
// has, and the paths that lead nowhere. A path goes through every item of a
// list, whether or not it is written with the brackets.
func pick(v any, paths []string) (picked any, missing []string) {
	want := make([]wanted, len(paths))
	for i, p := range paths {
		p = strings.NewReplacer("[]", "", "[*]", "").Replace(strings.TrimPrefix(p, "$"))
		want[i] = wanted{strings.TrimPrefix(p, "."), i}
	}
	found := make([]bool, len(paths))
	picked = prune(v, want, found)
	for i, ok := range found {
		if !ok {
			missing = append(missing, paths[i])
		}
	}
	return picked, missing
}

func prune(v any, want []wanted, found []bool) any {
	whole := false
	for _, w := range want {
		if w.rest == "" {
			found[w.n], whole = true, true
		}
	}
	switch v := v.(type) {
	case []any:
		if whole {
			return v
		}
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = prune(e, want, found)
		}
		return out
	case map[string]any:
		// A name may itself hold a dot, so every place the path could be
		// divided is tried against the names that are there.
		sub := map[string][]wanted{}
		for _, w := range want {
			for i := 0; i <= len(w.rest) && w.rest != ""; i++ {
				if i < len(w.rest) && w.rest[i] != '.' {
					continue
				}
				if _, ok := v[w.rest[:i]]; ok {
					sub[w.rest[:i]] = append(sub[w.rest[:i]], wanted{strings.TrimPrefix(w.rest[i:], "."), w.n})
				}
			}
		}
		out := make(map[string]any, len(sub))
		for k, w := range sub {
			// A path that goes on past a plain value names nothing there.
			if e := prune(v[k], w, found); e != nil || slices.ContainsFunc(w, func(w wanted) bool { return w.rest == "" }) {
				out[k] = e
			}
		}
		if whole {
			return v
		}
		return out
	default:
		if whole {
			return v
		}
		return nil
	}
}

// writeJSON writes v without padding, each object in a list on a line of its
// own, so that a part of it ends between two of them.
func writeJSON(b *bytes.Buffer, v any) {
	switch v := v.(type) {
	case map[string]any:
		b.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(v)) {
			if i > 0 {
				b.WriteByte(',')
			}
			writeScalar(b, k)
			b.WriteByte(':')
			writeJSON(b, v[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			if _, ok := e.(map[string]any); ok {
				b.WriteByte('\n')
			}
			writeJSON(b, e)
		}
		b.WriteByte(']')
	default:
		writeScalar(b, v)
	}
}

func writeScalar(b *bytes.Buffer, v any) {
	e := json.NewEncoder(b)
	e.SetEscapeHTML(false)
	// A string, a number, a boolean or null always encodes.
	_ = e.Encode(v)
	b.Truncate(b.Len() - 1) // the newline Encode ends with
}

// outline lists the fields v has, each as the path that picks it with an
// example of its value, the outermost first.
func outline(v any) string {
	type level struct {
		path   string
		values []any
	}
	var b strings.Builder
	// line reports whether there was room.
	line := func(s string) bool {
		if b.Len()+len(s)+1 > outlineCap {
			return false
		}
		b.WriteString(s + "\n")
		return true
	}
	const more = "(more fields lie deeper: pick an object to have all of it)\n"
	for queue := []level{{"", []any{v}}}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		// Lists are gone through to what they hold.
		for {
			var items []any
			lists, total := 0, 0
			for _, e := range at.values {
				if l, ok := e.([]any); ok {
					lists++
					total += len(l)
					items = append(items, l[:min(len(l), outlineSample)]...)
				}
			}
			if lists == 0 {
				break
			}
			name := at.path
			if name == "" {
				name = "the answer"
			}
			said := fmt.Sprintf("%s: a list of %d", name, total)
			if lists > 1 {
				said = fmt.Sprintf("%s: a list in each", name)
			}
			at.path += "[]"
			at.values = items[:min(len(items), outlineSample)]
			if s := example(at.values); s != "" {
				said += ", such as " + s
			}
			if !line(said) {
				return b.String() + more
			}
		}
		fields := map[string][]any{}
		for _, e := range at.values {
			if m, ok := e.(map[string]any); ok {
				for k, f := range m {
					fields[k] = append(fields[k], f)
				}
			}
		}
		prefix := at.path
		if prefix != "" {
			prefix += "."
		}
		names := slices.Sorted(maps.Keys(fields))
		for i, k := range names {
			if i == outlineKeys {
				if !line(fmt.Sprintf("%s… and %d more fields", prefix, len(names)-i)) {
					return b.String() + more
				}
				break
			}
			nested := slices.ContainsFunc(fields[k], func(e any) bool {
				switch e.(type) {
				case map[string]any, []any:
					return true
				}
				return false
			})
			said := prefix + k + ": " + example(fields[k])
			if nested {
				queue = append(queue, level{prefix + k, fields[k]})
				said = prefix + k + ": holds more"
			}
			if !line(said) {
				return b.String() + more
			}
		}
	}
	return b.String()
}

// example is the first plain value among values, cut short. It is null only
// when nothing else is there, and empty when none is plain.
func example(values []any) string {
	null := ""
	for _, v := range values {
		switch v.(type) {
		case map[string]any, []any:
			continue
		case nil:
			null = "null"
			continue
		}
		var b bytes.Buffer
		writeScalar(&b, v)
		s := b.String()
		const most = 48
		if len(s) > most {
			cut := most
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
			s = s[:cut] + "…"
		}
		return s
	}
	return null
}
