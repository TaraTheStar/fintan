// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
)

// A picture is sent to the box when it is picked, so that its person sees
// the copy the model will be given before they send it. Until then it is
// held here, in memory, and it is written down only with its message.

// PictureWait is how long a picked picture waits to be sent.
const PictureWait = time.Hour

// maxHeldPictures is how many one person's devices may have waiting at once.
// Past it the oldest goes: a page that was closed leaves its own behind, and
// those should not keep anybody from picking more.
const maxHeldPictures = 3 * picture.PerMessage

// Why pictures were not sent.
var (
	ErrPictureGone     = errors.New("a picture you picked is no longer waiting here: take it off and pick it again")
	ErrTooManyPictures = fmt.Errorf("a message takes at most %d pictures", picture.PerMessage)
	ErrPicturesWaiting = errors.New("the box is still reading the pictures you picked: wait a moment")
)

type heldPicture struct {
	id           string
	conversation string
	// device is the one it was picked on. Signing out there drops it.
	device string
	at     time.Time
	pic    picture.Picture
}

type heldPictures struct {
	mu sync.Mutex
	// all is oldest first.
	all []heldPicture
	// reading counts the files on their way in. Each is in memory whole
	// while it waits its turn.
	reading int
}

func (q *heldPictures) begin() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.reading >= picture.PerMessage {
		return false
	}
	q.reading++
	return true
}

func (q *heldPictures) done() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reading--
}

func (q *heldPictures) add(pics ...heldPicture) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.all = append(q.all, pics...)
	slices.SortStableFunc(q.all, func(a, b heldPicture) int { return a.at.Compare(b.at) })
	if over := len(q.all) - maxHeldPictures; over > 0 {
		q.all = slices.Delete(q.all, 0, over)
	}
}

func (q *heldPictures) drop(which func(heldPicture) bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.all = slices.DeleteFunc(q.all, which)
}

func (q *heldPictures) find(conversation, id string) (heldPicture, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range q.all {
		if p.id == id && p.conversation == conversation {
			return p, true
		}
	}
	return heldPicture{}, false
}

// take removes the pictures named and returns them, or none of them if one
// is missing.
func (q *heldPictures) take(conversation string, ids []string) ([]heldPicture, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]heldPicture, 0, len(ids))
	for _, id := range ids {
		i := slices.IndexFunc(q.all, func(p heldPicture) bool { return p.id == id && p.conversation == conversation })
		if i < 0 {
			return nil, false
		}
		out = append(out, q.all[i])
	}
	q.all = slices.DeleteFunc(q.all, func(p heldPicture) bool { return slices.Contains(ids, p.id) })
	return out, true
}

// HoldPicture reads a picture somebody picked for a conversation, makes the
// box's own copy of it, and holds that until it is sent. It returns what the
// picture is called meanwhile.
func (h *Home) HoldPicture(ctx context.Context, conversation, device string, r io.Reader) (string, picture.Picture, error) {
	// Said before the file is read, and again once its size is known.
	if err := h.Live.Takes(conversation, []picture.Picture{{}}); err != nil {
		return "", picture.Picture{}, err
	}
	if !h.held.begin() {
		return "", picture.Picture{}, ErrPicturesWaiting
	}
	defer h.held.done()
	p, err := picture.Read(ctx, r)
	if err != nil {
		return "", picture.Picture{}, err
	}
	if err := h.Live.Takes(conversation, []picture.Picture{p}); err != nil {
		return "", picture.Picture{}, err
	}
	held := heldPicture{id: box.NewID(), conversation: conversation, device: device, at: h.daemon.opts.Clock.Now(), pic: p}
	if _, ended, err := h.Store.ConversationPersona(conversation); err != nil {
		return "", picture.Picture{}, err
	} else if ended {
		return "", picture.Picture{}, person.ErrEnded
	}
	if !h.hold(held) {
		return "", picture.Picture{}, ErrLocked
	}
	return held.id, p, nil
}

// hold has pictures wait, if their person's key is held. It takes the lock
// the key is dropped under, so that none can land just after everything
// that was held because of the key has gone.
func (h *Home) hold(pics ...heldPicture) bool {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	if !h.Store.Unlocked() {
		return false
	}
	h.held.add(pics...)
	return true
}

// HeldPicture returns a picture that is waiting to be sent.
func (h *Home) HeldPicture(conversation, id string) (picture.Picture, error) {
	h.expirePictures()
	p, ok := h.held.find(conversation, id)
	if !ok {
		return picture.Picture{}, person.ErrNotFound
	}
	return p.pic, nil
}

// DropPicture forgets a picture its person took off before sending.
func (h *Home) DropPicture(conversation, id string) {
	h.held.drop(func(p heldPicture) bool { return p.id == id && p.conversation == conversation })
}

// DropPictures forgets every picture waiting in a conversation.
func (h *Home) DropPictures(conversation string) {
	h.held.drop(func(p heldPicture) bool { return p.conversation == conversation })
}

func (h *Home) expirePictures() {
	now := h.daemon.opts.Clock.Now()
	h.held.drop(func(p heldPicture) bool { return now.Sub(p.at) >= PictureWait })
}

// takePictures takes the pictures named for one message, having checked that
// the conversation's model can be sent them.
func (h *Home) takePictures(conversation string, ids []string) ([]heldPicture, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > picture.PerMessage {
		return nil, ErrTooManyPictures
	}
	h.expirePictures()
	pics, ok := h.held.take(conversation, ids)
	if !ok {
		return nil, ErrPictureGone
	}
	sizes := make([]picture.Picture, len(pics))
	for i, p := range pics {
		sizes[i] = p.pic
	}
	if err := h.Live.Takes(conversation, sizes); err != nil {
		h.hold(pics...)
		return nil, err
	}
	return pics, nil
}

func newPictures(held []heldPicture) []person.NewPicture {
	out := make([]person.NewPicture, len(held))
	for i, p := range held {
		out[i] = person.NewPicture{Picture: p.pic}
	}
	return out
}
