// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/seal"
)

// shot is a picture as the store is handed one. What is in it is words, so
// that they can be searched for in the files.
func shot(words, origin string) NewPicture {
	return NewPicture{Picture: picture.Picture{JPEG: []byte(words), Width: 640, Height: 480}, Origin: origin}
}

func send(t *testing.T, s *Store, conversation, text string, pics ...NewPicture) Message {
	t.Helper()
	m, err := s.AppendWithPictures(conversation, Message{Role: "user", Content: text}, pics)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func pictureFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, picturesDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func opens(t *testing.T, s *Store, conversation string, number int, want string) {
	t.Helper()
	if _, b, err := s.Picture(conversation, number); err != nil || string(b) != want {
		t.Fatalf("picture %d = %q, %v; want %q", number, b, err, want)
	}
}

func TestPicturesAreKeptWithTheirMessage(t *testing.T) {
	s := open(t)
	s.Unlock(seal.NewKey(), seal.NewPair())
	p := persona(t, s, "Wren")
	a, _ := s.NewConversation(p.ID)
	b, _ := s.NewConversation(p.ID)

	m := send(t, s, a.ID, "", shot("one", ""), shot("two", ""))
	if len(m.Pictures) != 2 || m.Pictures[0].Number != 1 || m.Pictures[1].Number != 2 || m.Pictures[0].Width != 640 {
		t.Fatalf("kept as %+v", m)
	}
	if m := send(t, s, b.ID, "other", shot("elsewhere", "")); m.Pictures[0].Number != 1 {
		t.Fatalf("another conversation begins at %d", m.Pictures[0].Number)
	}
	tool, err := s.AppendWithPictures(a.ID, Message{Role: "tool", Content: "here", Name: "look", ToolCallID: "c", Pictures: m.Pictures[:1]}, []NewPicture{shot("three", "/work/plot.png")})
	if err != nil || len(tool.Pictures) != 2 || tool.Pictures[0].Number != 1 || tool.Pictures[1].Number != 3 {
		t.Fatalf("a tool's result kept as %+v, %v", tool, err)
	}
	opens(t, s, a.ID, 1, "one")
	opens(t, s, a.ID, 3, "three")
	opens(t, s, b.ID, 1, "elsewhere")
	if _, _, err := s.Picture(b.ID, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a number of another conversation: %v", err)
	}
	if _, err := s.AppendMessage(b.ID, Message{Role: "tool", Pictures: []Picture{{Number: 3}}}); err == nil {
		t.Fatal("a message took a picture of another conversation")
	}

	msgs, err := s.Messages(a.ID)
	if err != nil || len(msgs) != 2 || len(msgs[0].Pictures) != 2 || len(msgs[1].Pictures) != 2 || msgs[1].Pictures[1].Origin != "/work/plot.png" {
		t.Fatalf("Messages = %+v, %v", msgs, err)
	}
	// Sent with no words, it is still there to read, to count and to list.
	lines, _, err := s.Transcript(a.ID, 0, 50)
	if err != nil || len(lines) != 2 || len(lines[0].Pictures) != 2 || lines[1].Pictures[1].Number != 3 {
		t.Fatalf("Transcript = %+v, %v", lines, err)
	}
	c, err := s.Conversation(a.ID)
	if err != nil || c.Turns != 1 || c.Preview != PictureLine {
		t.Fatalf("Conversation = %+v, %v", c, err)
	}
}

func TestAPictureIsNotInTheFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Unlock(seal.NewKey(), seal.NewPair())
	p := persona(t, s, "Wren")
	run, err := s.NewRun(Task{ID: 7, Persona: p.ID, Name: "watch"})
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := s.NewConversation(p.ID)
	gone, _ := s.NewConversation(p.ID)
	passing, _ := s.NewDisposableConversation(p.ID)
	none := func(when string) {
		t.Helper()
		for _, w := range []string{"aardvark", "bandicoot", "capybara", "dugong", "echidna"} {
			if held := filesHolding(t, dir, w); len(held) != 0 {
				t.Errorf("%s: %q is readable in %v", when, w, held)
			}
		}
	}
	send(t, s, kept.ID, "", shot("aardvark", "/work/echidna.png"))
	send(t, s, gone.ID, "", shot("bandicoot", ""))
	send(t, s, passing.ID, "", shot("capybara", ""))
	send(t, s, run.ID, "", shot("dugong", ""))
	none("while they are kept")
	if n := len(pictureFiles(t, dir)); n != 4 {
		t.Fatalf("%d files for four pictures", n)
	}
	// The check can fail: what is in the clear is found.
	if held := filesHolding(t, dir, kept.ID); len(held) == 0 {
		t.Fatal("a conversation's id was not found in the files")
	}

	// Ending keeps it, and a run's opens with its person's key alone.
	if err := s.EndConversation(kept.ID); err != nil {
		t.Fatal(err)
	}
	s.ForgetWorkingKey(run.ID)
	opens(t, s, kept.ID, 1, "aardvark")
	opens(t, s, run.ID, 1, "dugong")
	if _, err := s.AppendWithPictures(kept.ID, Message{Role: "user"}, []NewPicture{shot("late", "")}); !errors.Is(err, ErrEnded) {
		t.Fatalf("a picture sent to a finished conversation: %v", err)
	}
	if n := len(pictureFiles(t, dir)); n != 4 {
		t.Fatalf("a refused picture left a file: %d", n)
	}

	for i, id := range []string{gone.ID, passing.ID, run.ID} {
		if err := s.DeleteConversation(id); err != nil {
			t.Fatal(err)
		}
		if n := len(pictureFiles(t, dir)); n != 3-i {
			t.Fatalf("%d files after deleting %d", n, i+1)
		}
		none("after a delete")
	}
	opens(t, s, kept.ID, 1, "aardvark")

	if err := s.DeleteSealed(); err != nil {
		t.Fatal(err)
	}
	none("after starting again")
	if got := pictureFiles(t, dir); len(got) != 0 {
		t.Fatalf("starting again left %v", got)
	}
	for _, table := range []string{"pictures", "message_pictures"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%d rows left in %s, %v", n, table, err)
		}
	}
}

func TestAPictureIsLockedWithItsConversation(t *testing.T) {
	s := open(t)
	key, pair := seal.NewKey(), seal.NewPair()
	s.Unlock(key, pair)
	p := persona(t, s, "Wren")
	c, _ := s.NewConversation(p.ID)
	send(t, s, c.ID, "", shot("one", ""))
	s.Lock()
	if _, _, err := s.Picture(c.ID, 1); !errors.Is(err, ErrLocked) {
		t.Fatalf("opened without the key: %v", err)
	}
	if _, _, err := s.Transcript(c.ID, 0, 50); !errors.Is(err, ErrLocked) {
		t.Fatalf("a picture with no words was listed without the key: %v", err)
	}
	if _, err := s.AppendWithPictures(c.ID, Message{Role: "user"}, []NewPicture{shot("two", "")}); !errors.Is(err, ErrLocked) {
		t.Fatalf("kept without the key: %v", err)
	}
	if n := len(pictureFiles(t, s.dir)); n != 1 {
		t.Fatalf("a refused picture left a file: %d", n)
	}
	s.Unlock(key, pair)
	opens(t, s, c.ID, 1, "one")
}

// Somebody with the disk can move what they cannot read.
func TestAPictureMovedDoesNotOpen(t *testing.T) {
	s := open(t)
	s.Unlock(seal.NewKey(), seal.NewPair())
	p := persona(t, s, "Wren")
	a, _ := s.NewConversation(p.ID)
	b, _ := s.NewConversation(p.ID)
	send(t, s, a.ID, "", shot("one", ""), shot("two", ""))
	send(t, s, b.ID, "", shot("three", ""))
	ids, err := pictureIDs(s.db, a.ID)
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}

	raw, err := os.ReadFile(s.pictureFile(ids[0]))
	if err != nil {
		t.Fatal(err)
	}
	was, _ := os.ReadFile(s.pictureFile(ids[1]))
	if err := os.WriteFile(s.pictureFile(ids[1]), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := 0
	for n := 1; n <= 2; n++ {
		if _, _, err := s.Picture(a.ID, n); err == nil {
			opened++
		}
	}
	if opened != 1 {
		t.Fatalf("%d of two opened with one file copied over the other", opened)
	}
	if err := os.WriteFile(s.pictureFile(ids[1]), was, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.db.Exec(`UPDATE pictures SET key = (SELECT key FROM pictures WHERE conversation = ? AND number = 2) WHERE conversation = ? AND number = 1`, a.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Picture(a.ID, 1); err == nil {
		t.Fatal("a picture opened with another's key")
	}
	opens(t, s, a.ID, 2, "two")
	if _, err := s.db.Exec(`UPDATE pictures SET conversation = ?, number = 9 WHERE conversation = ? AND number = 2`, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Picture(b.ID, 9); err == nil {
		t.Fatal("a picture moved to another conversation opened")
	}
}

func TestAPictureFromBeforeThereWasAKeyIsSealedWithTheRest(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := persona(t, s, "Wren")
	c, _ := s.NewConversation(p.ID)
	send(t, s, c.ID, "", shot("aardvark", "/work/echidna.png"))
	if held := filesHolding(t, dir, "aardvark"); len(held) != 0 {
		t.Fatalf("the picture is readable in %v", held)
	}
	if remains, err := s.ClearRemains(); err != nil || !remains {
		t.Fatalf("ClearRemains = %v, %v", remains, err)
	}
	var plain string
	if err := s.db.QueryRow(`SELECT key FROM pictures`).Scan(&plain); err != nil || len(filesHolding(t, dir, plain)) == 0 {
		t.Fatalf("the key is not there to be sealed: %q, %v", plain, err)
	}

	s.Unlock(seal.NewKey(), seal.NewPair())
	if n, err := s.SealInPlace(); err != nil || n != 1 {
		t.Fatalf("sealed %d, %v", n, err)
	}
	for _, w := range []string{plain, "echidna"} {
		if held := filesHolding(t, dir, w); len(held) != 0 {
			t.Errorf("%q is still in %v", w, held)
		}
	}
	if remains, _ := s.ClearRemains(); remains {
		t.Error("something is still in the clear")
	}
	opens(t, s, c.ID, 1, "aardvark")
	s.Lock()
	if _, _, err := s.Picture(c.ID, 1); !errors.Is(err, ErrLocked) {
		t.Fatalf("opened without the key: %v", err)
	}
	s.Close()
}

func TestWhatNoMessageHasIsSweptWhenTheStoreOpens(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := persona(t, s, "Wren")
	c, _ := s.NewConversation(p.ID)
	passing, _ := s.NewDisposableConversation(p.ID)
	send(t, s, c.ID, "", shot("one", ""))
	send(t, s, passing.ID, "", shot("two", ""))
	if err := os.WriteFile(s.pictureFile("stray"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A disposable conversation's key is nowhere but in this process.
	var key []byte
	if err := s.db.QueryRow(`SELECT key FROM pictures WHERE conversation = ?`, passing.ID).Scan(&key); err != nil || !bytes.HasPrefix(key, []byte{1}) {
		t.Fatalf("a disposable conversation's picture has its key stored as %q, %v", key, err)
	}
	if n := len(pictureFiles(t, dir)); n != 3 {
		t.Fatalf("%d files", n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := len(pictureFiles(t, dir)); n != 1 {
		t.Fatalf("%d files after opening again", n)
	}
	opens(t, s, c.ID, 1, "one")
}
