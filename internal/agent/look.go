// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// maxFilesLookedAt is how many files one answer may open. Each is kept with
// the conversation, and the household has one reader of pictures between
// them, so a persona led into opening the same file for ever would fill the
// disk and hold everybody else up.
const maxFilesLookedAt = 30

// What the persona is told when there is nothing to look at.
var (
	errStillShown  = errors.New("that picture is still in front of you, where it was sent: look at it there")
	errNoFiles     = errors.New("there is no container in this conversation")
	errEnoughFiles = fmt.Errorf("one answer may open at most %d files: go by those you have seen", maxFilesLookedAt)
	errNoPicture   = errors.New("this conversation has no picture with that number")
	errNoRoomToSee = errors.New("there is no room left in the context for that picture")
)

// looker is the pictures seam of one conversation's tools. What a call asks
// to see is kept here until its result is written down, and goes with it.
//
// It is used inside a turn only, under the lock that serialises turns.
type looker struct {
	agent *Agent
	again []person.Picture
	fresh []person.NewPicture
	// files is how many this turn has asked for.
	files int
}

// Again implements tools.Pictures. The store is asked for a picture of this
// agent's own conversation, so a number from another is no number here.
func (l *looker) Again(number int) error {
	a := l.agent
	for _, id := range a.histIDs {
		for _, p := range a.pics[id] {
			if p.Number == number {
				return errStillShown
			}
		}
	}
	p, _, err := a.store.Picture(a.conversation, number)
	if errors.Is(err, person.ErrNotFound) {
		return errNoPicture
	}
	if err != nil {
		return fmt.Errorf("picture %d could not be opened", number)
	}
	if err := a.room(p.Width, p.Height); err != nil {
		return err
	}
	l.again = append(l.again, p)
	return nil
}

// File implements tools.Pictures. The file goes through the same reading a
// person's does, so what reaches the model and the page is never what was
// in the container but the box's own copy of it.
func (l *looker) File(ctx context.Context, path string) error {
	a := l.agent
	files, ok := a.toolCtx.Shell.(tools.FileReader)
	if !ok {
		return errNoFiles
	}
	if l.files++; l.files > maxFilesLookedAt {
		return errEnoughFiles
	}
	b, err := files.ReadFile(ctx, path, picture.MaxUpload)
	if err != nil {
		return err
	}
	p, err := picture.Read(ctx, bytes.NewReader(b))
	if err != nil {
		return err
	}
	if err := a.room(p.Width, p.Height); err != nil {
		return err
	}
	l.fresh = append(l.fresh, person.NewPicture{Picture: p, Origin: path})
	return nil
}

// begin starts a turn's count again.
func (l *looker) begin() {
	if l != nil {
		l.files = 0
	}
}

// take hands over what the last call asked to see.
func (l *looker) take() ([]person.Picture, []person.NewPicture) {
	if l == nil {
		return nil, nil
	}
	again, fresh := l.again, l.fresh
	l.again, l.fresh = nil, nil
	return again, fresh
}

// room clears the way for one more picture in a tool's result.
//
// Condensing leaves the newest few rounds whole, and a persona going through
// many pictures would fill the context with those alone. The ones looked at
// are held to a quarter of what the conversation works with, the oldest
// giving way first, and each can be looked at again.
func (a *Agent) room(width, height int) error {
	if err := a.takes([]picture.Picture{{Width: width, Height: height}}); err != nil {
		return errNoRoomToSee
	}
	budget := a.budget()
	if budget == 0 {
		return nil
	}
	held := picture.Tokens(width, height)
	for i := len(a.history) - 1; i >= 0; i-- {
		if a.history[i].Role != "tool" {
			continue
		}
		for _, p := range a.pics[a.histIDs[i]] {
			held += picture.Tokens(p.Width, p.Height)
		}
		if held > budget/4 {
			a.clearPictures(i)
		}
	}
	return nil
}

// see gives a conversation on a model that can see its pictures seam, if it
// is offered the tool that uses one, and takes the tool from one that
// cannot.
func (a *Agent) see() {
	if a.registry == nil {
		return
	}
	if _, offered := a.registry.Get(tools.LookToolName); !offered {
		return
	}
	if !a.vision || a.store == nil {
		a.registry = a.registry.Without(tools.LookToolName)
		return
	}
	tc := tools.Context{}
	if a.toolCtx != nil {
		tc = *a.toolCtx
	}
	a.looker = &looker{agent: a}
	tc.Pictures = a.looker
	a.toolCtx = &tc
}
