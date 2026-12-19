// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
)

// Files go between a person and their conversation's container through the
// page: one attached goes in, one wanted comes out. Neither passes through
// the model. What comes out was written by code that may have been steered
// by a hostile page, so it is only ever handed over as a download, never
// shown by this origin.

// maxAttach bounds one attached file.
const maxAttach = 32 << 20

// attachPath reports whether a request is a file being attached, the one
// request whose body is larger than a message.
func attachPath(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/conversations/") && strings.HasSuffix(r.URL.Path, "/files")
}

// container finds the conversation and refuses one that has no container.
func (s *Server) container(a *authn, id string) (person.Conversation, error) {
	c, err := a.conversation(id)
	if err != nil {
		return c, err
	}
	switch {
	case c.Ended():
		return c, conflict("this conversation is finished, and its container is gone")
	case c.Disposable || !a.home.Containers():
		return c, bad("this conversation has no container")
	}
	return c, nil
}

// fileError turns what the containers answer into something to show.
func fileError(err error) error {
	switch {
	case errors.Is(err, cell.ErrFull), errors.Is(err, cell.ErrKeepFull), errors.Is(err, cell.ErrCrowded):
		return conflict(err.Error())
	case errors.Is(err, cell.ErrNoFolder):
		return errNotFound
	case errors.Is(err, person.ErrEnded):
		return conflict("this conversation is finished, and its container is gone")
	case errors.Is(err, daemon.ErrNoContainers):
		return bad(err.Error())
	}
	return err
}

type fileJSON struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	Folder   bool   `json:"folder"`
	// Kept says it is in its person's kept directory, and so is there in
	// their other conversations too.
	Kept bool `json:"kept"`
}

// handleFiles lists one folder, the directory commands start in when none is
// named.
func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := s.container(a, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	folder := r.URL.Query().Get("folder")
	if folder == "" {
		folder = cell.WorkPath
	}
	if err := cell.CheckFolder(folder); err != nil {
		s.fail(w, r, bad(err.Error()))
		return
	}
	files, err := a.home.Files(r.Context(), c.ID, folder)
	if err != nil {
		s.fail(w, r, fileError(err))
		return
	}
	out := make([]fileJSON, 0, len(files.Entries))
	for _, f := range files.Entries {
		out = append(out, fileJSON{Path: f.Path, Name: path.Base(f.Path), Size: f.Size, Modified: f.Modified, Folder: f.Folder,
			Kept: strings.HasPrefix(f.Path, cell.KeepPath+"/")})
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out, "more": files.More, "maxAttach": maxAttach, "canDelete": !a.device.Narrowed})
}

// fileName reads what a browser called a file as one name: no directory, no
// control character, nothing that is not a name.
func fileName(raw string) (string, error) {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, raw)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || len(name) > 200 {
		return "", bad("the file needs a name, of at most 200 bytes")
	}
	return name, nil
}

// handleAttach puts a file its person chose into the conversation's
// container. It is the person's own act in their own conversation, as
// sending a message is, and takes a session.
func (s *Server) handleAttach(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := s.container(a, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := fileName(r.URL.Query().Get("name"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if a.home.Busy(c.ID) {
		// A command holds the container for as long as it runs.
		s.fail(w, r, errAnswering)
		return
	}
	slow := newPatience(w)
	body := http.MaxBytesReader(w, r.Body, maxAttach)
	at, err := a.home.Attach(r.Context(), c.ID, name, patientReader{body, slow})
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			// What arrived of it is removed with the conversation.
			s.fail(w, r, userError{http.StatusRequestEntityTooLarge, "that file is larger than 32 MB"})
			return
		}
		s.fail(w, r, fileError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": at})
}

// handleDownload hands a file of the container's to its person, as a file
// to save and never as a page.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request, a *authn) {
	s.download(w, r, a, cell.CheckPath, "", a.home.Download)
}

// handleDownloadFolder hands over a folder as one archive. What it holds was
// written by code, as a file was, and the same is true of how it is saved.
func (s *Server) handleDownloadFolder(w http.ResponseWriter, r *http.Request, a *authn) {
	s.download(w, r, a, cell.CheckFolder, ".tar.gz", a.home.DownloadFolder)
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, a *authn, check func(string) error, suffix string,
	from func(ctx context.Context, conversation, path string, w io.Writer) error) {
	c, err := s.container(a, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	at := r.URL.Query().Get("path")
	if err := check(at); err != nil {
		s.fail(w, r, bad(err.Error()))
		return
	}
	if a.home.Busy(c.ID) {
		s.fail(w, r, errAnswering)
		return
	}
	out := &download{w: w, slow: newPatience(w), name: path.Base(at) + suffix}
	if err := from(r.Context(), c.ID, at, out); err != nil {
		if out.begun {
			// Part of it has gone; the connection is cut so that what
			// arrived is not taken for the whole.
			panic(http.ErrAbortHandler)
		}
		if strings.Contains(err.Error(), "No such file") {
			err = errNotFound
		}
		s.fail(w, r, fileError(err))
		return
	}
	out.begin() // a file with nothing in it is still a file
}

// download writes the headers at the first byte, so that a file that cannot
// be read is still answered with an error.
type download struct {
	w     http.ResponseWriter
	slow  *patience
	name  string
	begun bool
}

func (d *download) begin() {
	if d.begun {
		return
	}
	d.begun = true
	h := d.w.Header()
	// A type no browser renders, a disposition that says to save it, and a
	// policy that would run nothing even if one opened it anyway.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(d.name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	d.w.WriteHeader(http.StatusOK)
}

func (d *download) Write(b []byte) (int, error) {
	d.begin()
	d.slow.writing(true)
	defer d.slow.writing(false)
	return d.w.Write(b)
}

// transferTime is the longest one file is on its way in or out, and
// transferStall the longest its person's side may stand still meanwhile. A
// container is held for as long as it takes.
var (
	transferTime  = daemon.FileTimeout + time.Minute
	transferStall = time.Minute
)

// patience lets a file take longer than the server lets a request. The
// server's limits are for what is small; a file over a slow connection is
// given time for as long as it keeps moving. Only waiting on the other side
// is counted against it, since a container can be quiet for minutes while
// it packs a folder.
type patience struct {
	rc  *http.ResponseController
	end time.Time
}

func newPatience(w http.ResponseWriter) *patience {
	p := &patience{rc: http.NewResponseController(w), end: time.Now().Add(transferTime)}
	p.reading(false)
	p.writing(false)
	return p
}

func (p *patience) until(waiting bool) time.Time {
	if stall := time.Now().Add(transferStall); waiting && stall.Before(p.end) {
		return stall
	}
	return p.end
}

// A connection that takes no deadline keeps the server's, which is what it
// had.
func (p *patience) reading(waiting bool) { _ = p.rc.SetReadDeadline(p.until(waiting)) }
func (p *patience) writing(waiting bool) { _ = p.rc.SetWriteDeadline(p.until(waiting)) }

type patientReader struct {
	io.Reader
	slow *patience
}

func (r patientReader) Read(b []byte) (int, error) {
	r.slow.reading(true)
	defer r.slow.reading(false)
	return r.Reader.Read(b)
}

// ---- the kept directory ----

type keptParams struct {
	Conversation string `json:"conversation"`
	Path         string `json:"path"`
}

func (s *Server) keptDelete(a *authn, raw json.RawMessage) (person.Conversation, string, error) {
	var p keptParams
	if err := decodeParams(raw, &p); err != nil {
		return person.Conversation{}, "", err
	}
	c, err := s.container(a, p.Conversation)
	if err != nil {
		return c, "", err
	}
	// The kept directory is every persona's, so a device limited to some
	// does not delete from it.
	if a.device.Narrowed {
		return c, "", errNarrowed
	}
	if err := cell.CheckPath(p.Path); err != nil || !strings.HasPrefix(p.Path, cell.KeepPath+"/") {
		return c, "", bad("that is not in your kept directory")
	}
	return c, p.Path, nil
}

func keptDeleteSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	_, at, err := s.keptDelete(a, raw)
	if err != nil {
		return shown{}, err
	}
	return say("Delete %q from your kept directory. It is gone from every conversation of yours and cannot be brought back.",
		strings.TrimPrefix(at, cell.KeepPath+"/"))
}

func keptDeleteFolderSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	_, at, err := s.keptDelete(a, raw)
	if err != nil {
		return shown{}, err
	}
	return say("Delete the folder %q from your kept directory, with everything in it. It is gone from every conversation of yours and cannot be brought back.",
		strings.TrimPrefix(at, cell.KeepPath+"/"))
}

func keptDeleteRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	return s.keptDeleteWith(a, raw, a.home.DeleteKept)
}

func keptDeleteFolderRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	return s.keptDeleteWith(a, raw, a.home.DeleteKeptFolder)
}

func (s *Server) keptDeleteWith(a *authn, raw json.RawMessage, from func(ctx context.Context, conversation, path string) error) (any, error) {
	c, at, err := s.keptDelete(a, raw)
	if err != nil {
		return nil, err
	}
	if a.home.Busy(c.ID) {
		return nil, errAnswering
	}
	if err := from(context.Background(), c.ID, at); err != nil {
		return nil, fileError(err)
	}
	return map[string]any{"ok": true}, nil
}

func (s *Server) keptEmpty(a *authn) error {
	if a.device.Narrowed {
		return errNarrowed
	}
	if !s.d.Containers() {
		return bad("this box is not set up to run code, so nothing is kept")
	}
	return nil
}

func keptEmptySummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	if err := s.keptEmpty(a); err != nil {
		return shown{}, err
	}
	return say("Delete every file in your kept directory, the files that are there in each of your conversations' containers. They cannot be brought back.")
}

func keptEmptyRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	if err := s.keptEmpty(a); err != nil {
		return nil, err
	}
	if err := a.home.EmptyKept(context.Background()); err != nil {
		return nil, fileError(err)
	}
	return map[string]any{"ok": true}, nil
}
