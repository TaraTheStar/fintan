// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
)

// Outside calendars, as the page keeps them.
//
// Adding one takes a touch: it is a standing fetch, made every hour with
// nobody there, and what it brings is shown to every persona of its person.
// Everything else takes the session: removing one takes a fetch away, and
// alerts are a person's own, as an event's are.
//
// **No answer here carries a link.** The page is sent the host and never
// the link again, so a stolen session reads a person's events and not the
// address they came from, which reads them for good.

// linkJSON is an outside calendar as the page shows it.
type linkJSON struct {
	ID        int64      `json:"id"`
	Label     string     `json:"label"`
	Host      string     `json:"host"`
	Alerts    []int      `json:"alerts"`
	FetchedAt *time.Time `json:"fetchedAt,omitempty"`
	TriedAt   *time.Time `json:"triedAt,omitempty"`
	// FailingSince and Problem are sent while the link cannot be fetched.
	FailingSince *time.Time `json:"failingSince,omitempty"`
	Problem      string     `json:"problem,omitempty"`
	Events       int        `json:"events"`
	Truncated    bool       `json:"truncated,omitempty"`
	UnknownZones []string   `json:"unknownZones,omitempty"`
}

func linkOut(l person.Link) linkJSON {
	out := linkJSON{ID: l.ID, Label: l.Label, Host: l.Host, Alerts: l.Alerts, Problem: l.Problem, Events: l.Events, Truncated: l.Truncated, UnknownZones: l.UnknownZones}
	if out.Alerts == nil {
		out.Alerts = []int{}
	}
	for _, f := range []struct {
		at  time.Time
		dst **time.Time
	}{{l.FetchedAt, &out.FetchedAt}, {l.TriedAt, &out.TriedAt}, {l.FailingSince, &out.FailingSince}} {
		if !f.at.IsZero() {
			at := f.at
			*f.dst = &at
		}
	}
	return out
}

func (s *Server) handleLinks(w http.ResponseWriter, r *http.Request, a *authn) {
	links, err := a.home.Calendar().Links()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]linkJSON, 0, len(links))
	for _, l := range links {
		out = append(out, linkOut(l))
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": out, "limit": person.MaxLinks, "everyMinutes": int(daemon.LinkEvery / time.Minute)})
}

type linkParams struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// plan checks what was asked for and returns the link as it would be
// fetched and the host that will be shown for it.
func (p *linkParams) plan(a *authn) (link, host string, err error) {
	// A device limited to some personas is limited because it may be lost,
	// and an outside calendar is shown to every persona.
	if a.device.Narrowed {
		return "", "", errNarrowed
	}
	// Everything that could refuse it is asked now, and the name is shown
	// as it will be kept.
	if p.Label, link, host, err = a.home.Store.CheckLink(p.Label, p.URL); err != nil {
		return "", "", err
	}
	return link, host, nil
}

func linkAddSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p linkParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	link, host, err := p.plan(a)
	if err != nil {
		return shown{}, err
	}
	// The link is shown in full this once, as every approval shows its
	// text: a sentence naming only the host would read the same whatever a
	// script in the page had put after it.
	return shown{
		Summary: fmt.Sprintf("Bring in the outside calendar %q from %s. The box fetches it about every %s by itself, shows its events in your calendar and to your personas, and cannot change them. "+
			"After this the link is kept on the box and shown to nobody, you included.", p.Label, host, wordsFor(daemon.LinkEvery)),
		Detail: link,
	}, nil
}

func wordsFor(d time.Duration) string {
	if d == time.Hour {
		return "hour"
	}
	return d.String()
}

func linkAddRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p linkParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if _, _, err := p.plan(a); err != nil {
		return nil, err
	}
	// The first fetch is made here, so that the page can say at once
	// whether the link works. It has its own limit on how long it takes.
	ctx, cancel := context.WithTimeout(context.Background(), daemon.LinkWaitTime)
	defer cancel()
	l, err := a.home.Calendar().AddLink(ctx, p.Label, p.URL)
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": linkOut(l)}, nil
}

func (s *Server) handleLinkRemove(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	found, err := a.home.Calendar().RemoveLink(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLinkAlerts(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Alerts []int `json:"alerts"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	l, err := a.home.Calendar().SetLinkAlerts(id, in.Alerts)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"link": linkOut(l)})
}

// handleLinkFetch fetches an outside calendar now. A fetch that fails is
// not an error here: the link is sent back saying what went wrong.
func (s *Server) handleLinkFetch(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Asked for again within a minute, the answer is what the last try
	// found: the page costs nothing to ask from, and each fetch is a request
	// to somebody else's server, made in this box's name.
	l, err := a.home.Store.Link(id)
	if err == nil && (l.TriedAt.IsZero() || s.now().Sub(l.TriedAt) >= time.Minute) {
		l, err = a.home.Calendar().Fetch(r.Context(), id)
	}
	if errors.Is(err, person.ErrNotFound) {
		s.fail(w, r, errNotFound)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"link": linkOut(l)})
}

// handleEventAlerts sets when a person is told of an outside event, which
// is the one thing about it that is set here. Link true puts it back on
// the alerts its calendar's events have.
func (s *Server) handleEventAlerts(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Alerts []int `json:"alerts"`
		Link   bool  `json:"link"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	cal := a.home.Calendar()
	e, found, err := cal.Event(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	if e.From == nil {
		s.fail(w, r, bad("that is one of your own events; change it as a whole"))
		return
	}
	var out person.Event
	if in.Link {
		out, err = cal.LinkAlerts(id)
	} else {
		e.Alerts = in.Alerts
		out, err = cal.Change(e, cal.Now())
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": eventOut(out)})
}
