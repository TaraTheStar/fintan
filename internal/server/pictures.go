// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/picture"
)

// A picture comes in as whatever file its person picked and goes out as the
// JPEG the box made of it, which is also what the model is given. Nothing
// here ever hands back the file that came in.

// picturePath reports whether a request is a picture being picked, whose
// body is larger than a message.
func picturePath(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/conversations/") && strings.HasSuffix(r.URL.Path, "/pictures")
}

// pictureError turns why a picture was not taken into something to show.
func pictureError(err error) error {
	switch {
	case errors.Is(err, picture.ErrTooLarge):
		return userError{http.StatusRequestEntityTooLarge, err.Error()}
	case picture.Refused(err):
		return userError{http.StatusUnsupportedMediaType, err.Error()}
	case errors.Is(err, agent.ErrCannotSee), errors.Is(err, agent.ErrNoRoom), errors.Is(err, daemon.ErrTooManyPictures):
		return bad(err.Error())
	case errors.Is(err, daemon.ErrPictureGone), errors.Is(err, daemon.ErrPicturesWaiting):
		return conflict(err.Error())
	}
	return err
}

// handlePicturePick takes a file its person picked and answers with what the
// box's copy of it is called until the message is sent.
func (s *Server) handlePicturePick(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	slow := newPatience(w)
	// One byte past the limit is read, to tell a file at it from one over.
	body := http.MaxBytesReader(w, r.Body, picture.MaxUpload+1)
	id, p, err := a.home.HoldPicture(r.Context(), c.ID, a.device.ID, patientReader{body, slow})
	if err != nil {
		s.fail(w, r, pictureError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "width": p.Width, "height": p.Height})
}

// handlePictureWaiting shows a picture that has not been sent.
func (s *Server) handlePictureWaiting(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := a.home.HeldPicture(c.ID, r.PathValue("picture"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePicture(w, p.JPEG)
}

// handlePictureDrop takes a picture off before it is sent.
func (s *Server) handlePictureDrop(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	a.home.DropPicture(c.ID, r.PathValue("picture"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePicture shows a picture of a conversation. The page asks for it by
// itself, for as long as it shows the conversation, so asking does not count
// as its person being there.
func (s *Server) handlePicture(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	_, jpeg, err := a.home.Store.Picture(c.ID, number)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePicture(w, jpeg)
}

func writePicture(w http.ResponseWriter, jpeg []byte) {
	h := w.Header()
	h.Set("Content-Type", picture.MIME)
	h.Set("Content-Length", strconv.Itoa(len(jpeg)))
	// Opened by itself it is a picture and can be nothing else.
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(jpeg)
}
