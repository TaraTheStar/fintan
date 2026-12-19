// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/TaraTheStar/azoth/netsec"

	"github.com/TaraTheStar/fintan/internal/feed"
	"github.com/TaraTheStar/fintan/internal/guard"
	"github.com/TaraTheStar/fintan/internal/person"
)

// How outside calendars are fetched.
const (
	// LinkEvery is how often a link is fetched, and LinkEveryMost the
	// longest a file that asks for longer is left.
	LinkEvery     = time.Hour
	LinkEveryMost = 24 * time.Hour
	// linksLookEvery is how often the box looks for a link that is due.
	linksLookEvery = 5 * time.Minute
	// maxLinkBody is the largest file read.
	maxLinkBody = 10 << 20
	// linkExpandEvery is how long a file that says it has not changed is
	// taken at its word. The span kept moves on with the days, so the whole
	// file is asked for again at least this often.
	linkExpandEvery = 24 * time.Hour
)

// linkTimeout is how long fetching one link may take. Reading what it sent
// has a limit of its own, in feed, so that a slow host leaves the reading
// its whole time and is reported as slow, not as a file too tangled to
// read. A variable so that a test need not wait for it.
var linkTimeout = 30 * time.Second

// readFeed reads what a link sent. A variable so that a test can hold the
// reading back past the fetch's limit.
var readFeed = feed.Read

// LinkWaitTime is how long a person who asked for a fetch waits for it and
// the reading after it: inside the limit the server has for writing them an
// answer. What is not done by then is recorded as not read, and the loop,
// which nobody waits on, tries again with the whole of both limits.
const LinkWaitTime = 50 * time.Second

// linksLoop fetches each outside calendar when it is due, with nobody
// signed in, and keeps the alerts of their events queued as time passes.
func (h *Home) linksLoop(ctx context.Context) {
	defer h.loops.Done()
	for {
		now := h.daemon.opts.Clock.Now()
		links, err := h.Store.Links()
		if err != nil {
			h.daemon.log.Error("cannot list outside calendars", "err", err)
		}
		for _, l := range links {
			if ctx.Err() != nil {
				return
			}
			h.fetchDue(ctx, l.ID)
		}
		if len(links) > 0 {
			if err := h.Store.QueueOutsideAlerts(now); err != nil {
				h.daemon.log.Error("cannot queue the alerts of outside events", "err", err)
			}
			h.alerts.Reconcile()
		}
		if h.daemon.opts.Clock.Sleep(ctx, linksLookEvery) != nil {
			return
		}
	}
}

// linkDue reports whether a link should be fetched now: every hour, or as
// seldom as its file asks, up to a day. One that is failing is tried again
// every hour whatever its file said.
func linkDue(l person.Link, now time.Time) bool {
	if l.TriedAt.IsZero() {
		return true
	}
	every := LinkEvery
	if l.FailingSince.IsZero() && l.Every > every {
		every = min(l.Every, LinkEveryMost)
	}
	return now.Sub(l.TriedAt) >= every
}

// linkClient is the client outside calendars are fetched with: the guarded
// one, so a link cannot reach the box's own network, and https at every
// hop, so the link is never sent in the clear.
func (d *Daemon) linkClient() *http.Client {
	c := d.opts.LinkClient
	if c == nil {
		c = guard.Client(nil, d.log)
	}
	out := *c
	out.Timeout = linkTimeout
	next := c.CheckRedirect
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errNotHTTPS
		}
		if next != nil {
			return next(req, via)
		}
		return nil
	}
	return &out
}

var errNotHTTPS = errors.New("redirected to something that is not https")

// FetchLink fetches one outside calendar now and records what came of it.
// What it returns is why it failed, in words chosen here: an error from the
// fetch quotes the link, and the link is a secret.
func (h *Home) FetchLink(ctx context.Context, id int64) error {
	h.linkMu.Lock()
	defer h.linkMu.Unlock()
	return h.fetchLink(ctx, id)
}

// fetchDue fetches a link if it is due. It looks with the lock held, so a
// link that is being added and fetched for the first time is not fetched a
// second time by the loop that noticed it.
func (h *Home) fetchDue(ctx context.Context, id int64) {
	h.linkMu.Lock()
	defer h.linkMu.Unlock()
	if l, err := h.Store.Link(id); err == nil && linkDue(l, h.daemon.opts.Clock.Now()) {
		_ = h.fetchLink(ctx, id)
	}
}

// fetchLink is FetchLink with linkMu held.
func (h *Home) fetchLink(ctx context.Context, id int64) error {
	now := h.daemon.opts.Clock.Now()
	l, err := h.Store.Link(id)
	if err != nil {
		return err
	}
	events, meta, unchanged, problem := h.readLink(ctx, l, now)
	switch {
	case problem != "":
		tell, err := h.Store.LinkFailed(id, problem, now)
		if err != nil {
			return err
		}
		h.daemon.log.Info("an outside calendar could not be fetched", "person", h.person, "host", l.Host, "why", problem)
		if tell {
			h.notify(person.Notice{Kind: NoticeCalendar, Title: l.Label,
				Body: "This outside calendar has not been fetched for a day: " + problem + ". What is shown of it may be out of date."})
		}
		return errors.New(problem)
	case unchanged:
		return h.Store.LinkUnchanged(id, now)
	}
	if err := h.Store.LinkRead(id, events, meta, now); err != nil {
		return err
	}
	h.alerts.Reconcile()
	return nil
}

// readLink fetches a link and reads what it sent. problem is empty when it
// worked; unchanged is true when the server said the file is as it was.
func (h *Home) readLink(ctx context.Context, l person.Link, now time.Time) (events []person.OutsideEvent, meta person.LinkMeta, unchanged bool, problem string) {
	secret, err := h.Store.LinkSecret(l.ID)
	if err != nil {
		return nil, meta, false, "it is no longer here"
	}
	fetching, cancel := context.WithTimeout(guard.WithOrigin(ctx, "outside calendar"), linkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fetching, http.MethodGet, secret.URL, nil)
	if err != nil {
		return nil, meta, false, "the link cannot be read as one"
	}
	req.Header.Set("Accept", "text/calendar, text/plain;q=0.5")
	req.Header.Set("User-Agent", "fintan")
	// A file that has not changed is not sent again, unless what is kept of
	// it was read too long ago to still cover the days ahead.
	if !l.FetchedAt.IsZero() && now.Sub(l.FetchedAt) < linkExpandEvery && l.FailingSince.IsZero() {
		if secret.ETag != "" {
			req.Header.Set("If-None-Match", secret.ETag)
		}
		if secret.Modified != "" {
			req.Header.Set("If-Modified-Since", secret.Modified)
		}
	}
	resp, err := h.daemon.linkClient().Do(req)
	if err != nil {
		var denied *netsec.DeniedError
		switch {
		case errors.As(err, &denied):
			return nil, meta, false, "it is on a private network, and those are not fetched"
		case errors.Is(err, errNotHTTPS):
			return nil, meta, false, "it sends the fetch on to somewhere that is not https"
		case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
			return nil, meta, false, "it did not answer in time"
		}
		return nil, meta, false, "it could not be reached"
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, meta, true, ""
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden,
		resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusGone:
		return nil, meta, false, fmt.Sprintf("it answered %d: the link may have been changed or withdrawn where the calendar is kept", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, meta, false, fmt.Sprintf("it answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLinkBody+1))
	if err != nil {
		return nil, meta, false, "it stopped answering part way"
	}
	if len(body) > maxLinkBody {
		return nil, meta, false, fmt.Sprintf("it is larger than %d MB", maxLinkBody>>20)
	}
	f, err := readFeed(ctx, body, now.Add(-person.OutsideBack), now.Add(person.OutsideAhead), now.Location())
	if err != nil {
		switch {
		case errors.Is(err, feed.ErrTangled):
			return nil, meta, false, "what it sent is too large or too tangled to read"
		case ctx.Err() != nil:
			return nil, meta, false, "it was not read before the box stopped waiting for it"
		}
		return nil, meta, false, "what it sent is not a calendar"
	}
	events = make([]person.OutsideEvent, len(f.Events))
	for i, e := range f.Events {
		events[i] = person.OutsideEvent{
			UID: e.UID, Original: e.Original, Title: e.Title, Place: e.Place, Notes: e.Notes,
			AllDay: e.AllDay, Start: e.Start, End: e.End, TZ: e.TZ, Busy: e.Busy,
		}
	}
	meta = person.LinkMeta{ETag: resp.Header.Get("ETag"), Modified: resp.Header.Get("Last-Modified"), Every: f.Every, Truncated: f.Truncated, UnknownZones: f.UnknownZones}
	return events, meta, false, ""
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// ---- the page's side ----

// Links returns this person's outside calendars. None of them holds its link.
func (c Calendar) Links() ([]person.Link, error) { return c.home.Store.Links() }

// AddLink brings an outside calendar in and fetches it once, so that its
// person sees at once whether the link works. A link that does not is still
// added: what went wrong is shown beside it, and it is tried again.
func (c Calendar) AddLink(ctx context.Context, label, link string) (person.Link, error) {
	c.home.linkMu.Lock()
	defer c.home.linkMu.Unlock()
	l, err := c.home.Store.AddLink(label, link, c.Now())
	if err != nil {
		return person.Link{}, err
	}
	_ = c.home.fetchLink(ctx, l.ID)
	return c.home.Store.Link(l.ID)
}

// RemoveLink takes an outside calendar away with all of its events.
func (c Calendar) RemoveLink(id int64) (bool, error) {
	c.home.linkMu.Lock()
	defer c.home.linkMu.Unlock()
	found, err := c.home.Store.RemoveLink(id)
	c.home.alerts.Reconcile()
	return found, err
}

// SetLinkAlerts sets the alerts the events of an outside calendar have
// unless one has its own.
func (c Calendar) SetLinkAlerts(id int64, alerts []int) (person.Link, error) {
	if err := c.home.Store.SetLinkAlerts(id, alerts, c.Now()); err != nil {
		return person.Link{}, err
	}
	c.home.alerts.Reconcile()
	return c.home.Store.Link(id)
}

// Fetch fetches an outside calendar now, because its person asked.
func (c Calendar) Fetch(ctx context.Context, id int64) (person.Link, error) {
	if _, err := c.home.Store.Link(id); err != nil {
		return person.Link{}, err
	}
	// Not ended by the page going away. A fetch cut short is recorded as a
	// calendar that could not be reached, which it was not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), LinkWaitTime)
	defer cancel()
	_ = c.home.FetchLink(ctx, id)
	return c.home.Store.Link(id)
}

// LinkAlerts puts an outside event back on the alerts its calendar's events
// have, undoing alerts set on it alone.
func (c Calendar) LinkAlerts(id int64) (person.Event, error) {
	out, err := c.home.Store.ResetOutsideAlerts(id, c.Now())
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}
