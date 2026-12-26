// SPDX-License-Identifier: AGPL-3.0-or-later

// Package server is the network-facing part of fintan: HTTPS, the JSON API
// the web UI speaks, the event stream, and the UI's static files.
//
// Three rules shape every handler here.
//
//   - A session reads and chats. Anything that changes what the box will do
//     later, or deletes what a person has said or a persona remembered, goes
//     through a passkey touch bound to that one action (touch.go).
//   - What a device sees follows from whose it is and which personas it is
//     limited to. Every handler that returns or accepts something belonging
//     to a persona asks the device whether it reaches that persona, and
//     answers "not found" when it does not.
//   - A handler opens only the Home of the person the session belongs to.
//     There is no handler that takes a person's id from the request.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
)

// Options configures New.
type Options struct {
	Daemon *daemon.Daemon
	// Origin is the address people type, exactly as a browser sends it in
	// the Origin header: scheme, host and any port, no trailing slash.
	Origin string
	// RPID is the host passkeys are bound to.
	RPID string
	// UI is the built web UI. nil serves a plain page saying it is not built.
	UI fs.FS
	// Cert reports the served certificate's expiry, for the sign-in page.
	// nil means unknown.
	Cert func() (notAfter time.Time, ok bool)
	// ModelName is shown to people so they can see which model is answering.
	ModelName string
	// Version and Source say what this box runs and where its source is. The
	// licence has whoever serves a changed fintan offer that to its people.
	Version, Source string
	Log             *slog.Logger
	Now             func() time.Time // nil → time.Now
}

// Server holds the handlers.
type Server struct {
	d       *daemon.Daemon
	origin  string
	host    string // the origin's host[:port], what Host must say
	rpID    string
	ui      fs.FS
	page    string // names the page ui holds, and changes when it does
	cert    func() (time.Time, bool)
	model   string
	version string
	source  string
	log     *slog.Logger
	now     func() time.Time
	pending *pendingStore
	signins *signins
	mux     *http.ServeMux
	hsts    bool
}

// New builds the server.
func New(o Options) (*Server, error) {
	u, err := url.Parse(o.Origin)
	if err != nil || u.Host == "" {
		return nil, errors.New("server: origin is not an address")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{
		d: o.Daemon, origin: o.Origin, host: u.Host, rpID: o.RPID, ui: o.UI,
		cert: o.Cert, model: o.ModelName, log: o.Log, now: o.Now,
		version: o.Version, source: o.Source,
		pending: newPendingStore(o.Now),
		signins: newSignins(o.Now),
		mux:     http.NewServeMux(),
		hsts:    pinsHTTPS(u.Hostname()),
	}
	if o.UI != nil {
		// The page names its scripts and styles by what is in them, so it is
		// another page whenever any of them is.
		if b, err := fs.ReadFile(o.UI, "index.html"); err == nil {
			s.page = fmt.Sprintf("%x", sha256.Sum256(b))[:12]
		}
	}
	s.routes()
	return s, nil
}

// ServeHTTP applies what holds for every request, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	if s.hsts {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}

	// The Host must be the name the operator configured. Anything else is a
	// request that reached this box under another name, which is what a DNS
	// rebinding attempt looks like from here.
	if !strings.EqualFold(r.Host, s.host) {
		http.Error(w, "this box does not answer to that name", http.StatusMisdirectedRequest)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if !s.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "this request did not come from fintan's own pages")
			return
		}
		// Nothing under /api is cacheable: every answer is somebody's.
		w.Header().Set("Cache-Control", "no-store")
		// A file being attached, or a picture picked, is bounded where it
		// is read, at its own size.
		if !attachPath(r) && !picturePath(r) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
	}
	s.mux.ServeHTTP(w, r)
}

// maxBody bounds a request body. The largest legitimate one is a message or
// a persona's character.
const maxBody = 256 << 10

// sameOrigin is the cross-site check for the API, on top of the session
// cookie being SameSite=Strict.
//
// A request that changes something must carry an Origin header equal to the
// configured origin; browsers send one on every cross-origin request and on
// every same-origin request that is not a GET or HEAD. Where the browser
// also sends Sec-Fetch-Site, anything but same-origin is refused, which
// covers the reads too.
func (s *Server) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return origin == "" || origin == s.origin
	default:
		return origin == s.origin
	}
}

// setSecurityHeaders is the page's side of limiting what a script in it can
// do. The content policy allows nothing that does not come from this box: no
// inline script or style, no remote image, font, frame or connection. A
// model's reply or a fetched page that carried markup would have nowhere to
// load from and nowhere to send to.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", strings.Join([]string{
		"default-src 'none'",
		"script-src 'self'",
		"style-src 'self'",
		"font-src 'self'",
		"img-src 'self' data:",
		"connect-src 'self'",
		"manifest-src 'self'",
		"base-uri 'none'",
		"form-action 'none'",
		"frame-ancestors 'none'",
	}, "; "))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()")
}

// pinsHTTPS reports whether the origin's host should be pinned to HTTPS.
//
// A browser keeps that pin per host, whatever the port, for as long as it is
// told to. On a real name that is the point. On localhost or a bare address
// it would break every other plain-HTTP server a developer runs there, for a
// year, after one visit.
func pinsHTTPS(hostname string) bool {
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") {
		return false
	}
	return net.ParseIP(hostname) == nil
}

func (s *Server) routes() {
	m := s.mux
	// Open to anyone who can reach the box.
	m.HandleFunc("GET /api/state", s.handleState)
	m.HandleFunc("POST /api/link", s.handleLink)
	m.HandleFunc("POST /api/join/begin", s.handleJoinBegin)
	m.HandleFunc("POST /api/join/finish", s.handleJoinFinish)
	m.HandleFunc("POST /api/signin/begin", s.handleSigninBegin)
	m.HandleFunc("POST /api/signin/finish", s.handleSigninFinish)

	// A session, locked or not.
	m.HandleFunc("POST /api/signout", s.signedIn(s.handleSignout))
	m.HandleFunc("POST /api/unlock/begin", s.signedIn(s.handleUnlockBegin))
	m.HandleFunc("POST /api/unlock/finish", s.signedIn(s.handleUnlockFinish))

	// Everything below needs the person's key held as well.
	m.HandleFunc("GET /api/me", s.authed(s.handleMe))
	m.HandleFunc("GET /api/events", s.watching(s.handleEvents))

	m.HandleFunc("POST /api/touch/begin", s.authed(s.handleTouchBegin))
	m.HandleFunc("POST /api/touch/finish", s.authed(s.handleTouchFinish))
	m.HandleFunc("POST /api/passkey/renew/finish", s.authed(s.handleRenewFinish))
	m.HandleFunc("POST /api/passkey/renew/tried", s.authed(s.handleRenewTried))

	m.HandleFunc("GET /api/about", s.authed(s.handleAboutList))
	m.HandleFunc("GET /api/personas/{persona}/memory", s.authed(s.handleMemoryList))

	m.HandleFunc("GET /api/conversations", s.authed(s.handleConversations))
	m.HandleFunc("POST /api/conversations", s.authed(s.handleConversationNew))
	m.HandleFunc("GET /api/conversations/{id}", s.authed(s.handleConversation))
	m.HandleFunc("POST /api/conversations/{id}/messages", s.authed(s.handleMessage))
	m.HandleFunc("POST /api/conversations/{id}/pictures", s.authed(s.handlePicturePick))
	m.HandleFunc("GET /api/conversations/{id}/pictures/{number}", s.watching(s.handlePicture))
	m.HandleFunc("GET /api/conversations/{id}/pictures/waiting/{picture}", s.watching(s.handlePictureWaiting))
	m.HandleFunc("POST /api/conversations/{id}/pictures/waiting/{picture}/drop", s.authed(s.handlePictureDrop))
	m.HandleFunc("POST /api/conversations/{id}/end", s.authed(s.handleConversationEnd))
	m.HandleFunc("POST /api/conversations/{id}/stop", s.authed(s.handleConversationStop))
	m.HandleFunc("POST /api/conversations/{id}/title", s.authed(s.handleConversationTitle))
	m.HandleFunc("POST /api/conversations/{id}/clear", s.authed(s.handleConversationClear))
	m.HandleFunc("POST /api/conversations/{id}/compact", s.authed(s.handleConversationCompact))
	m.HandleFunc("POST /api/conversations/{id}/model", s.authed(s.handleConversationModel))
	m.HandleFunc("GET /api/conversations/{id}/forgetting", s.authed(s.handleForgetting))
	m.HandleFunc("DELETE /api/conversations/{id}/forgetting/{record}", s.authed(s.handleForgettingDecline))
	m.HandleFunc("GET /api/conversations/{id}/network", s.authed(s.handleNetwork))
	m.HandleFunc("POST /api/conversations/{id}/network/decline", s.authed(s.handleNetworkDecline))
	m.HandleFunc("POST /api/conversations/{id}/network/withdraw", s.authed(s.handleNetworkWithdraw))
	m.HandleFunc("GET /api/conversations/{id}/files", s.authed(s.handleFiles))
	m.HandleFunc("POST /api/conversations/{id}/files", s.authed(s.handleAttach))
	m.HandleFunc("GET /api/conversations/{id}/files/download", s.authed(s.handleDownload))
	m.HandleFunc("GET /api/conversations/{id}/files/download-folder", s.authed(s.handleDownloadFolder))
	m.HandleFunc("POST /api/conversations/{id}/secrets/withdraw", s.authed(s.handleSecretWithdraw))
	m.HandleFunc("GET /api/secrets", s.authed(s.handleSecrets))
	m.HandleFunc("POST /api/secrets/remove", s.authed(s.handleSecretRemove))
	m.HandleFunc("POST /api/secrets/host-key", s.authed(s.handleHostKey))
	m.HandleFunc("GET /api/hosts", s.authed(s.handleHosts))
	m.HandleFunc("POST /api/hosts/forget", s.authed(s.handleHostForget))

	m.HandleFunc("GET /api/reminders", s.authed(s.handleReminders))
	m.HandleFunc("DELETE /api/reminders/{id}", s.authed(s.handleReminderCancel))
	m.HandleFunc("GET /api/calendar", s.authed(s.handleCalendar))
	m.HandleFunc("POST /api/calendar", s.authed(s.handleEventAdd))
	m.HandleFunc("POST /api/calendar/{id}", s.authed(s.handleEventChange))
	m.HandleFunc("POST /api/calendar/{id}/occurrence", s.authed(s.handleOccurrence))
	m.HandleFunc("POST /api/calendar/{id}/alerts", s.authed(s.handleEventAlerts))
	m.HandleFunc("GET /api/calendar-links", s.authed(s.handleLinks))
	m.HandleFunc("DELETE /api/calendar-links/{id}", s.authed(s.handleLinkRemove))
	m.HandleFunc("POST /api/calendar-links/{id}/alerts", s.authed(s.handleLinkAlerts))
	m.HandleFunc("POST /api/calendar-links/{id}/fetch", s.authed(s.handleLinkFetch))
	m.HandleFunc("GET /api/calendar-removed", s.authed(s.handleRemoved))
	m.HandleFunc("POST /api/calendar-removed/{id}", s.authed(s.handleRemovedPutBack))
	m.HandleFunc("DELETE /api/calendar-removed/{id}", s.authed(s.handleRemovedForget))
	m.HandleFunc("DELETE /api/calendar/{id}", s.authed(s.handleEventRemove))
	m.HandleFunc("GET /api/notices", s.authed(s.handleNotices))
	m.HandleFunc("POST /api/notices/{id}/read", s.authed(s.handleNoticeRead))
	m.HandleFunc("GET /api/push", s.authed(s.handlePush))
	m.HandleFunc("POST /api/push", s.authed(s.handlePushSubscribe))
	m.HandleFunc("POST /api/push/kinds", s.authed(s.handlePushKinds))
	m.HandleFunc("DELETE /api/push", s.authed(s.handlePushOff))
	m.HandleFunc("GET /api/search", s.authed(s.handleSearch))

	m.HandleFunc("GET /api/tasks", s.authed(s.handleTasks))
	m.HandleFunc("POST /api/tasks/{id}/pause", s.authed(s.handleTaskPause))
	m.HandleFunc("POST /api/tasks/{id}/run", s.authed(s.handleTaskRun))
	m.HandleFunc("DELETE /api/tasks/{id}", s.authed(s.handleTaskRemove))
	m.HandleFunc("DELETE /api/task-proposals/{id}", s.authed(s.handleProposalDismiss))

	m.HandleFunc("POST /api/recovery/confirm", s.authed(s.handleRecoveryConfirm))
	m.HandleFunc("GET /api/devices", s.authed(s.handleDevices))
	m.HandleFunc("POST /api/devices/{id}/narrow", s.authed(s.handleDeviceNarrow))
	m.HandleFunc("GET /api/people", s.authed(s.handlePeople))
	m.HandleFunc("POST /api/people/{id}/models/withdraw", s.authed(s.handleModelWithdraw))
	m.HandleFunc("POST /api/people/{id}/containers/off", s.authed(s.handleContainersOff))

	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint")
	})
	m.HandleFunc("/", s.handleUI)
}

// ---- sessions ----

// cookieName carries the __Host- prefix, which a browser honours only for a
// cookie that is Secure, has no Domain and has Path=/. A page on a sibling
// name therefore cannot plant one.
const cookieName = "__Host-fintan"

func (s *Server) setSession(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/",
		Expires: expires, MaxAge: int(expires.Sub(s.now()).Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// authn is who a request is: a signed-in device, its person, and that
// person's Home. Handlers receive it; none builds one.
type authn struct {
	device box.Device
	person box.Person
	home   *daemon.Home
	token  string
}

// reaches reports whether this device may see a persona.
func (a *authn) reaches(persona string) bool { return a.device.Reaches(persona) }

// seesNotice reports whether this device is shown a notice
// (daemon.SeesNotice).
func (a *authn) seesNotice(kind, persona string) bool {
	return daemon.SeesNotice(a.device, kind, persona)
}

// reach is the list of personas this device is limited to, or nil when it
// reaches all of them. It is the form the search takes.
func (a *authn) reach() []string {
	if !a.device.Narrowed {
		return nil
	}
	if a.device.Personas == nil {
		return []string{}
	}
	return a.device.Personas
}

// session resolves the request's cookie.
func (s *Server) session(r *http.Request) (*authn, error) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil, box.ErrNotFound
	}
	d, p, err := s.d.Box.Session(c.Value)
	if err != nil {
		return nil, err
	}
	home, err := s.d.Home(p.ID)
	if err != nil {
		return nil, err
	}
	return &authn{device: d, person: p, home: home, token: c.Value}, nil
}

// signedIn admits any request with a session, locked or not. It is for the
// few things a locked device can do: unlock, and sign out.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, *authn)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, err := s.session(r)
		if errors.Is(err, box.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "not signed in")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		h(w, r, a)
	}
}

// errLocked is what a signed-in device is told while its person's key is
// not held: the session is good and opens nothing until a passkey is
// touched.
var errLocked = userError{http.StatusLocked, "locked: touch your passkey to open this"}

// authed admits a request with a session whose person's key is held. A
// session alone is not enough to read: the key is dropped when its person
// has been away, and a cookie taken from their browser does not bring it
// back.
//
// Everything is behind this, and not only what is sealed. A locked page
// shows nothing, so there is nothing for it to ask for.
func (s *Server) authed(h func(http.ResponseWriter, *http.Request, *authn)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, a *authn) {
		// A device that came by a recover link reads nothing until it has
		// opened its person's key itself, whoever else has it open. It
		// does not count as its person asking, either.
		if a.device.Recovering || !a.home.Asking() {
			s.fail(w, r, errLocked)
			return
		}
		h(w, r, a)
	})
}

// watching admits what authed does and does not count as the person asking.
// It is for what a page does by itself: one left open reconnects whenever
// the network blinks, and would hold its person's key for as long as it was
// left.
func (s *Server) watching(h func(http.ResponseWriter, *http.Request, *authn)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, a *authn) {
		if a.device.Recovering || !a.home.Unlocked() {
			s.fail(w, r, errLocked)
			return
		}
		h(w, r, a)
	})
}

// ---- JSON plumbing ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// userError is an error whose text is meant for the person: a name that is
// too long, a link that has been used. Anything else is logged and answered
// with a sentence that says nothing about the inside of the box.
type userError struct {
	status int
	msg    string
}

func (e userError) Error() string { return e.msg }

func bad(msg string) error       { return userError{http.StatusBadRequest, msg} }
func forbidden(msg string) error { return userError{http.StatusForbidden, msg} }
func conflict(msg string) error  { return userError{http.StatusConflict, msg} }

var errNotFound = userError{http.StatusNotFound, "not found"}

// fail answers an error. Not-found from either store reads the same as a
// thing the device may not see, on purpose.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ue userError
	var refused *person.Refusal
	switch {
	case errors.As(err, &ue):
		writeError(w, ue.status, ue.msg)
	case errors.As(err, &refused):
		writeError(w, http.StatusBadRequest, refused.Reason)
	case errors.Is(err, box.ErrNotFound), errors.Is(err, person.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, person.ErrEnded):
		writeError(w, http.StatusConflict, person.ErrEnded.Error())
	case errors.Is(err, box.ErrLinkSpent):
		writeError(w, http.StatusGone, box.ErrLinkSpent.Error())
	case errors.Is(err, daemon.ErrLocked):
		writeError(w, errLocked.status, errLocked.msg)
	case errors.Is(err, daemon.ErrNoContainers):
		writeError(w, http.StatusBadRequest, daemon.ErrNoContainers.Error())
	case errors.Is(err, daemon.ErrContainersOff):
		writeError(w, http.StatusForbidden, daemon.ErrContainersOff.Error())
	case errors.Is(err, context.Canceled):
		// The browser went away; there is nobody to answer.
	default:
		s.log.Error("request failed", "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "something went wrong on the box")
	}
}

// readJSON decodes a request body, refusing anything that is not a single
// JSON object of the expected shape. The Content-Type is required: a form
// posted from another site cannot be application/json without a preflight
// the browser will not pass.
func readJSON(r *http.Request, v any) error {
	ct := r.Header.Get("Content-Type")
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	if !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		return userError{http.StatusUnsupportedMediaType, "the request must be JSON"}
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return userError{http.StatusRequestEntityTooLarge, "that is too large"}
		}
		return bad("the request could not be read")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("the request could not be read")
	}
	return nil
}

// ---- the web UI ----

// handleUI serves the built UI. Hashed assets are immutable; the page itself
// is never cached, so a new build is picked up on the next load. Routing is
// in the fragment, so every path that is not a file is an error rather than
// the page: there is no path a link can put a token in.
func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.ui == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "fintan is running, but this binary was built without its web UI.\nBuild it with `make` and start again.\n")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	f, err := fs.Stat(s.ui, name)
	if err != nil || f.IsDir() {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	http.ServeFileFS(w, r, s.ui, name)
}
