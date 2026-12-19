// SPDX-License-Identifier: AGPL-3.0-or-later

package feed

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

// A file may describe the zones it writes times in, each as a VTIMEZONE: the
// offsets it moves between and the rule for when. A name this box knows is
// read by its own rules, which are kept up to date; one it does not know is
// read by what the file says of it. Go has no way to make a zone from rules,
// but reads one from the compiled form the system's zone files are in, so
// the file's rules are stepped into a list of changes and written that way.

// The bounds on the zones one file describes.
const (
	// maxZones is how many it may describe.
	maxZones = 32
	// maxObservances is how many sets of rules one zone may have.
	maxObservances = 16
	// maxOnsets is how many times one set of rules is stepped. A yearly
	// rule from 1601, which Outlook writes, reaches 2100 in five hundred.
	maxOnsets = 600
	// zonesUntil is how far the changes are stepped. Past it the last
	// offset holds.
	zonesUntil = 2100
)

// fileZones reads the zones a calendar describes, by the name it gives
// each. One that cannot be read is left out, and a time in it is read as a
// time in a zone nobody described.
func fileZones(cal *ical.Calendar) map[string]*time.Location {
	out := map[string]*time.Location{}
	for _, child := range cal.Children {
		if child.Name != ical.CompTimezone {
			continue
		}
		if len(out) >= maxZones {
			break
		}
		p := child.Props.Get(ical.PropTimezoneID)
		if p == nil {
			continue
		}
		id := strings.TrimSpace(p.Value)
		if id == "" || out[id] != nil {
			continue
		}
		if loc, err := describedZone(id, child); err == nil {
			out[id] = loc
		}
	}
	return out
}

// change is one moment a zone moves to another offset.
type change struct {
	at     int64 // seconds since 1970, UTC
	offset int   // seconds east of UTC
	dst    bool
	name   string
}

// describedZone makes a zone from one VTIMEZONE.
func describedZone(id string, comp *ical.Component) (*time.Location, error) {
	var changes []change
	var before *change
	n := 0
	for _, obs := range comp.Children {
		dst := obs.Name == ical.CompTimezoneDaylight
		if !dst && obs.Name != ical.CompTimezoneStandard {
			continue
		}
		if n++; n > maxObservances {
			break
		}
		from, err1 := utcOffset(obs.Props.Get(ical.PropTimezoneOffsetFrom))
		to, err2 := utcOffset(obs.Props.Get(ical.PropTimezoneOffsetTo))
		if err1 != nil || err2 != nil {
			continue
		}
		onsets := observanceOnsets(obs)
		if len(onsets) == 0 {
			continue
		}
		name := zoneAbbrev(obs.Props.Get(ical.PropTimezoneName), to)
		for _, wall := range onsets {
			// An onset is written in the time that was in force up to it.
			c := change{at: wall.Unix() - int64(from), offset: to, dst: dst, name: name}
			changes = append(changes, c)
			if before == nil || c.at < before.at {
				first := change{at: c.at, offset: from, dst: false, name: zoneAbbrev(nil, from)}
				before = &first
			}
		}
	}
	if before == nil {
		return nil, fmt.Errorf("zone %q describes no change", id)
	}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].at < changes[j].at })
	return time.LoadLocationFromTZData(id, tzif(*before, changes))
}

// observanceOnsets returns the wall times one set of rules begins at: its
// start, each time its rule comes round, and each date it lists.
func observanceOnsets(obs *ical.Component) []time.Time {
	p := obs.Props.Get(ical.PropDateTimeStart)
	if p == nil {
		return nil
	}
	// The start is a wall time with no zone, by definition; it is read as
	// if it were UTC and the offset taken off afterwards.
	first, err := time.Parse("20060102T150405", strings.TrimSpace(p.Value))
	if err != nil {
		return nil
	}
	end := time.Date(zonesUntil, 1, 1, 0, 0, 0, 0, time.UTC)
	out := []time.Time{first}
	if opt, err := obs.Props.RecurrenceRule(); err == nil && opt != nil && opt.Freq <= rrule.DAILY {
		opt.Dtstart = first
		// The rule's own end may be written in UTC; compared as a wall time
		// it is out by hours at most, and the next rule takes over anyway.
		if opt.Until.IsZero() || opt.Until.After(end) {
			opt.Until = end
		}
		if rule, err := rrule.NewRRule(*opt); err == nil {
			out = out[:0]
			next := rule.Iterator()
			for len(out) < maxOnsets {
				t, ok := next()
				if !ok {
					break
				}
				out = append(out, t)
			}
		}
	}
	for _, rp := range obs.Props.Values(ical.PropRecurrenceDates) {
		for _, v := range strings.Split(rp.Value, ",") {
			if t, err := time.Parse("20060102T150405", strings.TrimSpace(v)); err == nil && len(out) < 2*maxOnsets {
				out = append(out, t)
			}
		}
	}
	return out
}

// utcOffset reads an offset such as "+0130" or "-050000".
func utcOffset(p *ical.Prop) (int, error) {
	if p == nil {
		return 0, fmt.Errorf("no offset")
	}
	v := strings.TrimSpace(p.Value)
	if len(v) != 5 && len(v) != 7 || (v[0] != '+' && v[0] != '-') {
		return 0, fmt.Errorf("unreadable offset")
	}
	var h, m, s int
	if _, err := fmt.Sscanf(v[1:5], "%02d%02d", &h, &m); err != nil {
		return 0, err
	}
	if len(v) == 7 {
		if _, err := fmt.Sscanf(v[5:], "%02d", &s); err != nil {
			return 0, err
		}
	}
	if h > 23 || m > 59 || s > 59 {
		return 0, fmt.Errorf("unreadable offset")
	}
	off := h*3600 + m*60 + s
	if v[0] == '-' {
		off = -off
	}
	return off, nil
}

// zoneAbbrev is the short name shown for an offset: the file's own, if it is
// a plain one, and otherwise the offset written out.
func zoneAbbrev(p *ical.Prop, offset int) string {
	if p != nil {
		v := strings.TrimSpace(p.Value)
		plainName := len(v) >= 3 && len(v) <= 6
		for _, r := range v {
			if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
				plainName = false
			}
		}
		if plainName {
			return v
		}
	}
	sign := '+'
	if offset < 0 {
		sign, offset = '-', -offset
	}
	if offset%3600 == 0 {
		return fmt.Sprintf("%c%02d", sign, offset/3600)
	}
	return fmt.Sprintf("%c%02d%02d", sign, offset/3600, offset%3600/60)
}

// tzif writes changes in the compiled form of a zone file, version 2, which
// is what time.LoadLocationFromTZData reads. Its first part, for readers of
// 32-bit times, is left empty, as the format allows. The offset before the
// first change is the first kind listed and no change uses it, which is how
// a reader knows it is the one for times before them all.
func tzif(before change, changes []change) []byte {
	type kind struct {
		offset int
		dst    bool
		name   string
	}
	kinds := []kind{{before.offset, false, before.name}}
	index := map[kind]int{}
	var abbrevs bytes.Buffer
	names := map[string]int{}
	nameAt := func(n string) int {
		if i, ok := names[n]; ok {
			return i
		}
		names[n] = abbrevs.Len()
		abbrevs.WriteString(n)
		abbrevs.WriteByte(0)
		return names[n]
	}
	nameAt(before.name)
	var times []int64
	var which []byte
	last := -1
	for _, c := range changes {
		k := kind{c.offset, c.dst, c.name}
		i, ok := index[k]
		if !ok {
			// A real zone has a handful. The names of these few fit the
			// one byte that points at each.
			if len(kinds) >= 32 {
				continue
			}
			i = len(kinds)
			kinds = append(kinds, k)
			index[k] = i
			nameAt(k.name)
		}
		if i == last || len(times) > 0 && c.at == times[len(times)-1] {
			continue
		}
		times, which, last = append(times, c.at), append(which, byte(i)), i
	}

	var b bytes.Buffer
	header := func(timecnt, typecnt, charcnt int) {
		b.WriteString("TZif2")
		b.Write(make([]byte, 15))
		for _, n := range []int{0, 0, 0, timecnt, typecnt, charcnt} {
			_ = binary.Write(&b, binary.BigEndian, uint32(n))
		}
	}
	header(0, 0, 0)
	header(len(times), len(kinds), abbrevs.Len())
	for _, t := range times {
		_ = binary.Write(&b, binary.BigEndian, t)
	}
	b.Write(which)
	for _, k := range kinds {
		_ = binary.Write(&b, binary.BigEndian, int32(k.offset))
		dst := byte(0)
		if k.dst {
			dst = 1
		}
		b.WriteByte(dst)
		b.WriteByte(byte(names[k.name]))
	}
	b.Write(abbrevs.Bytes())
	return b.Bytes()
}
