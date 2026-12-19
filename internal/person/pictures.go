// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/seal"
)

// A picture in a conversation is a file of its own, sealed with a key of its
// own, and the key is kept with the conversation. It is not in the database
// because deleting writes the whole database out afresh, over the one
// connection this store has.

// Picture is one picture of a conversation, without what is in it.
type Picture struct {
	// Number is what the picture is called in its conversation, from 1.
	Number        int
	Width, Height int
	// Origin is where it was in a container, and empty for one its person
	// sent.
	Origin string
}

// NewPicture is a picture about to be kept with a message.
type NewPicture struct {
	picture.Picture
	Origin string
}

// PictureLine stands for a message that is a picture and no words, where a
// conversation is shown by its last line or its first.
const PictureLine = "Picture"

const picturesDir = "pictures"

func (s *Store) pictureFile(id string) string { return filepath.Join(s.dir, picturesDir, id) }

func pictureBound(conversation, id, what string) string {
	return "i|" + conversation + "|" + id + "|" + what
}

// keptFile is a picture whose file is written and whose row is not.
type keptFile struct {
	id  string
	key []byte
	NewPicture
}

// writePictures seals each picture into a file of its own.
func (s *Store) writePictures(conversation string, pics []NewPicture) (kept []keptFile, err error) {
	if len(pics) == 0 {
		return nil, nil
	}
	defer func() {
		if err != nil {
			s.removePictures(keptIDs(kept))
		}
	}()
	if err := os.MkdirAll(filepath.Join(s.dir, picturesDir), 0o700); err != nil {
		return nil, err
	}
	for _, p := range pics {
		f := keptFile{id: box.NewID(), key: seal.NewKey(), NewPicture: p}
		sealed, err := seal.Seal(f.key, p.JPEG, pictureBound(conversation, f.id, "file"))
		if err != nil {
			return kept, err
		}
		kept = append(kept, f)
		if err := writeSynced(s.pictureFile(f.id), sealed); err != nil {
			return kept, fmt.Errorf("keep a picture: %w", err)
		}
	}
	return kept, nil
}

// writeSynced writes a new file and waits for the disk, since the row that
// says the file is there is about to be.
func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Sync(), f.Close())
}

func keptIDs(kept []keptFile) []string {
	ids := make([]string, len(kept))
	for i, k := range kept {
		ids[i] = k.id
	}
	return ids
}

// removePictures removes the files of pictures whose rows are gone. One that
// cannot be removed opens for nobody by then, and is swept when the store is
// next opened.
func (s *Store) removePictures(ids []string) {
	for _, id := range ids {
		_ = os.Remove(s.pictureFile(id))
	}
}

// addPictures records a message's pictures: the new ones, which take the next
// numbers of their conversation, and those already there that it shows again.
func (s *Store) addPictures(tx *sql.Tx, k sealer, conversation string, message int64, again []Picture, kept []keptFile) ([]Picture, error) {
	var out []Picture
	for _, p := range again {
		var id string
		err := tx.QueryRow(`SELECT id FROM pictures WHERE conversation = ? AND number = ?`, conversation, p.Number).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("picture %d: %w", p.Number, err)
		}
		if _, err := tx.Exec(`INSERT INTO message_pictures (message, picture) VALUES (?, ?)`, message, id); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if len(kept) == 0 {
		return out, nil
	}
	var last int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(number), 0) FROM pictures WHERE conversation = ?`, conversation).Scan(&last); err != nil {
		return nil, err
	}
	for _, f := range kept {
		last++
		key, err := k.seal(base64.StdEncoding.EncodeToString(f.key), pictureBound(conversation, f.id, "key"))
		if err != nil {
			return nil, err
		}
		origin, err := k.seal(f.Origin, pictureBound(conversation, f.id, "origin"))
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO pictures (id, conversation, number, width, height, key, origin, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			f.id, conversation, last, f.Width, f.Height, key, origin, s.stamp()); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO message_pictures (message, picture) VALUES (?, ?)`, message, f.id); err != nil {
			return nil, err
		}
		out = append(out, Picture{Number: last, Width: f.Width, Height: f.Height, Origin: f.Origin})
	}
	return out, nil
}

// picturesOf returns the pictures of each message of a conversation, from
// the message after a given one on.
func (s *Store) picturesOf(k sealer, conversation string, after int64) (map[int64][]Picture, error) {
	rows, err := s.db.Query(`SELECT mp.message, p.id, p.number, p.width, p.height, p.origin
		FROM pictures p JOIN message_pictures mp ON mp.picture = p.id
		WHERE p.conversation = ? AND mp.message > ? ORDER BY mp.message, p.number`, conversation, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Picture{}
	for rows.Next() {
		// A picture sent with no words has nothing else in its message
		// that would refuse.
		if !k.clear && k.key == nil {
			return nil, ErrLocked
		}
		var message int64
		var id string
		var p Picture
		var origin stored
		if err := rows.Scan(&message, &id, &p.Number, &p.Width, &p.Height, &origin); err != nil {
			return nil, err
		}
		if p.Origin, err = k.open(origin, pictureBound(conversation, id, "origin")); err != nil {
			return nil, err
		}
		out[message] = append(out[message], p)
	}
	return out, rows.Err()
}

// Picture opens one picture of a conversation by its number. Like a message,
// it needs the key its conversation is sealed with.
func (s *Store) Picture(conversation string, number int) (Picture, []byte, error) {
	k, err := s.sealerFor(conversation)
	if err != nil {
		return Picture{}, nil, err
	}
	p := Picture{Number: number}
	var id string
	var sealedKey, origin stored
	err = s.db.QueryRow(`SELECT id, width, height, key, origin FROM pictures WHERE conversation = ? AND number = ?`, conversation, number).
		Scan(&id, &p.Width, &p.Height, &sealedKey, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return Picture{}, nil, ErrNotFound
	}
	if err != nil {
		return Picture{}, nil, err
	}
	if p.Origin, err = k.open(origin, pictureBound(conversation, id, "origin")); err != nil {
		return Picture{}, nil, err
	}
	text, err := k.open(sealedKey, pictureBound(conversation, id, "key"))
	if err != nil {
		return Picture{}, nil, err
	}
	key, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return Picture{}, nil, err
	}
	sealed, err := os.ReadFile(s.pictureFile(id))
	if err != nil {
		return Picture{}, nil, fmt.Errorf("picture %d: %w", number, err)
	}
	jpeg, err := seal.Open(key, sealed, pictureBound(conversation, id, "file"))
	if err != nil {
		return Picture{}, nil, fmt.Errorf("picture %d: %w", number, err)
	}
	return p, jpeg, nil
}

// pictureIDs lists the files of a conversation's pictures, or of every
// conversation's when it is empty.
func pictureIDs(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, conversation string) ([]string, error) {
	rows, err := db.Query(`SELECT id FROM pictures WHERE ? = '' OR conversation = ?`, conversation, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// sweepPictures removes every file with no row: one written just before the
// box stopped, or left when its row was deleted. It is called while the
// store is being opened, when no message is on its way in.
func (s *Store) sweepPictures() error {
	entries, err := os.ReadDir(filepath.Join(s.dir, picturesDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	ids, err := pictureIDs(s.db, "")
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, id := range ids {
		known[id] = true
	}
	for _, e := range entries {
		if known[e.Name()] || e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if err := os.Remove(s.pictureFile(e.Name())); err != nil {
			return err
		}
	}
	return nil
}
