// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/TaraTheStar/fintan/internal/seal"
)

// What a person says is sealed with their data key before it is written:
// a message's content, its tool calls and their results, the summaries a
// conversation is condensed into, a conversation's title, the key of each
// picture in it and where it came from, and the words of a task a persona
// proposed. Everything that orders, counts or routes a conversation stays in
// the clear: ids, persona, role, times, model, a picture's size, and whether
// it is ended.
//
// The Store is handed the key while its person has unlocked and loses it
// when they lock. Callers go on reading and writing plain text; a read or
// write that needs the key while it is away answers ErrLocked.

// ErrLocked is returned for anything that needs the person's key while the
// box does not hold it.
var ErrLocked = errors.New("locked: this needs its person's key")

// keyring is the Store's hold on its person's key.
type keyring struct {
	mu sync.RWMutex
	// sealing is set once this person has a key. From then on nothing that
	// is sealed is ever written in the clear, held key or not.
	sealing bool
	// settled is set once everything this person said before they had a
	// key is known to have been sealed. From then on a value found in the
	// clear where a sealed one belongs was put there by something else, and
	// is refused. See Settle.
	settled bool
	// data is the key, and nil while locked.
	data []byte
	// public is the public half of this person's key pair, which the box
	// always has: with it a run of a task is sealed for them while they
	// are away. private is the other half, held only while unlocked.
	public  *seal.PublicKey
	private *seal.PrivateKey
	// retired is the private half of the pair this person had before,
	// held while what was sealed to it is sealed again (Reseal), so that a
	// conversation read in the middle still opens.
	retired *seal.PrivateKey
	// renewing is held by whatever seals a conversation's key to the
	// public half and writes it down, and by Reseal throughout, so that no
	// key sealed to the old pair is written after Reseal has looked.
	renewing sync.Mutex
	// working holds the keys of conversations that have one of their own:
	// a run of a task while it works, and a disposable conversation for as
	// long as it lives. They are never written, and outlive Lock, since a
	// run works with nobody there.
	working map[string][]byte
	// opened holds the keys of finished runs that the private key has
	// opened since unlocking, so a list does not open each again.
	opened map[string][]byte
}

// Seals marks this person as having a key, without handing it over: what
// they say from here is sealed, and until Unlock nothing sealed with their
// data key can be read or written. public is the public half of their key
// pair.
func (s *Store) Seals(public *seal.PublicKey) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	s.keys.sealing = true
	s.keys.public = public
}

// Unlock hands the Store its person's data key and the private half of
// their key pair. The Store keeps its own copy of the key, which Lock
// wipes.
func (s *Store) Unlock(data []byte, private *seal.PrivateKey) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	s.keys.sealing = true
	s.keys.data = append([]byte(nil), data...)
	s.keys.private = private
	s.keys.public = private.PublicKey()
	s.keys.opened = map[string][]byte{}
}

// Settle records that nothing of this person's is left in the clear to be
// sealed: every value that belongs sealed is, and each of their secrets is
// bound to what it is for.
//
// Until then a value in the clear is taken for one written before there was
// a key, read as it is, and sealed at the next unlock. That is how a person
// comes to have a key at all, and it would also let whoever can write the
// disk, without being able to read it, plant words in a conversation or a
// value in a secret and have the box seal them as its person's own. Once
// settled, such a value is refused.
//
// The caller knows it from something the disk cannot forge: how the private
// half of this person's key pair was sealed. It stays known when the key is
// taken away.
func (s *Store) Settle() {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	s.keys.settled = true
}

// ErrPlanted is returned for a value found in the clear where everything was
// already sealed.
var ErrPlanted = errors.New("this was not written by the box: it is in the clear where everything of its person's is sealed")

// Lock takes the key away, and with it everything the Store held in the
// clear because of it.
func (s *Store) Lock() {
	s.keys.mu.Lock()
	clear(s.keys.data)
	s.keys.data, s.keys.private, s.keys.retired = nil, nil, nil
	for _, k := range s.keys.opened {
		clear(k)
	}
	s.keys.opened = nil
	s.keys.mu.Unlock()
	s.dropIndex()
}

// Unlocked reports whether the Store can read and write what is sealed: it
// holds the key, or its person has none and nothing is sealed.
func (s *Store) Unlocked() bool {
	s.keys.mu.RLock()
	defer s.keys.mu.RUnlock()
	return !s.keys.sealing || s.keys.data != nil
}

// sealer seals and opens the values of one operation. It is taken once, so
// that an operation sees the key held or not held throughout. Most
// conversations are sealed with their person's data key; a run of a task
// has a key of its own (resolve).
type sealer struct {
	clear  bool   // this person has no key: values are written as they are
	key    []byte // nil while locked
	strict bool   // nothing is left in the clear: a value found so is refused
}

func (s *Store) sealer() sealer {
	s.keys.mu.RLock()
	defer s.keys.mu.RUnlock()
	if !s.keys.sealing {
		return sealer{clear: true}
	}
	// A copy, so that a Lock in the middle of an operation wipes the
	// Store's key and not the one this operation is finishing with.
	return sealer{key: append([]byte(nil), s.keys.data...), strict: s.keys.settled}
}

func runKeyBound(conversation string) string { return "run|" + conversation }

// newWorkingKey makes a key for a conversation that is sealed apart from
// its person's data key, holds it while the conversation is written, and
// returns it sealed to their public key for the conversation's row. A
// person with no key gets nil: nothing of theirs is sealed.
func (s *Store) newWorkingKey(conversation string) ([]byte, error) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	if !s.keys.sealing {
		return nil, nil
	}
	if s.keys.public == nil {
		return nil, errors.New("this person has a key and the store was not given its public half")
	}
	key := seal.NewKey()
	sealed, err := seal.SealTo(s.keys.public, key, runKeyBound(conversation))
	if err != nil {
		return nil, err
	}
	if s.keys.working == nil {
		s.keys.working = map[string][]byte{}
	}
	s.keys.working[conversation] = key
	return sealed, nil
}

// newVolatileKey makes a key for a disposable conversation. It is held here
// and written nowhere, sealed or otherwise, so nothing that reads the disk
// opens the conversation, and neither does this box once it has restarted.
// It does not depend on its person having a key: a conversation that keeps
// nothing is sealed for everybody.
func (s *Store) newVolatileKey(conversation string) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	if s.keys.working == nil {
		s.keys.working = map[string][]byte{}
	}
	s.keys.working[conversation] = seal.NewKey()
}

// ForgetWorkingKey drops the key a conversation was being written with.
// From here it opens only with its person's private key.
func (s *Store) ForgetWorkingKey(conversation string) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	clear(s.keys.working[conversation])
	delete(s.keys.working, conversation)
}

func (s *Store) forgetWorkingKeys() {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	for id, k := range s.keys.working {
		clear(k)
		delete(s.keys.working, id)
	}
}

// Reseal seals again, to this person's public key, every conversation's key
// that was sealed to the pair old was the private half of, and reports how
// many it did. It is for the unlock that has just replaced that pair. A key
// that old does not open is left as it is: it was sealed to the new pair
// already, by a pass cut short or by a run since, so Reseal can be run
// again over the same rows after anything stops it.
//
// The rows are all written in one transaction. old is used to read with
// until Reseal has finished; a Reseal that fails leaves it in use until
// Lock, and the caller keeps its own copy to try again with.
func (s *Store) Reseal(old *seal.PrivateKey) (int, error) {
	s.keys.renewing.Lock()
	defer s.keys.renewing.Unlock()
	s.keys.mu.Lock()
	public, private := s.keys.public, s.keys.private
	if private == nil {
		s.keys.mu.Unlock()
		return 0, ErrLocked
	}
	s.keys.retired = old
	s.keys.mu.Unlock()

	type row struct {
		id     string
		sealed []byte
	}
	var found []row
	rows, err := s.db.Query(`SELECT id, key_sealed FROM conversations WHERE key_sealed IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.sealed); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, r := range found {
		key, err := seal.OpenWith(old, r.sealed, runKeyBound(r.id))
		if err != nil {
			continue
		}
		again, err := seal.SealTo(public, key, runKeyBound(r.id))
		clear(key)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE conversations SET key_sealed = ? WHERE id = ?`, again, r.id); err != nil {
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.keys.mu.Lock()
	if s.keys.retired == old {
		s.keys.retired = nil
	}
	s.keys.mu.Unlock()
	return n, nil
}

// resolve returns the sealer for one conversation, given the key its row
// holds sealed to its person: none for a conversation sealed with the data
// key itself.
func (s *Store) resolve(conversation string, keySealed []byte) (sealer, error) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	// A conversation with a key of its own was sealed from its first
	// word, whoever its person is, so nothing of it was ever in the clear.
	if key, ok := s.keys.working[conversation]; ok {
		return sealer{key: append([]byte(nil), key...), strict: true}, nil
	}
	if len(keySealed) == 0 {
		if !s.keys.sealing {
			return sealer{clear: true}, nil
		}
		return sealer{key: append([]byte(nil), s.keys.data...), strict: s.keys.settled}, nil
	}
	if s.keys.private == nil {
		return sealer{strict: true}, nil // locked: whatever is sealed answers ErrLocked
	}
	key, ok := s.keys.opened[conversation]
	if !ok {
		var err error
		key, err = seal.OpenWith(s.keys.private, keySealed, runKeyBound(conversation))
		if err != nil && s.keys.retired != nil {
			key, err = seal.OpenWith(s.keys.retired, keySealed, runKeyBound(conversation))
		}
		if err != nil {
			return sealer{}, fmt.Errorf("a conversation's key does not open with its person's: %w", err)
		}
		s.keys.opened[conversation] = key
	}
	return sealer{key: append([]byte(nil), key...), strict: true}, nil
}

// sealerFor returns the sealer for one conversation, reading its row. It
// asks the database, so it is called before a query's rows are open.
func (s *Store) sealerFor(conversation string) (sealer, error) {
	var keySealed []byte
	err := s.db.QueryRow(`SELECT key_sealed FROM conversations WHERE id = ?`, conversation).Scan(&keySealed)
	if errors.Is(err, sql.ErrNoRows) {
		return sealer{}, ErrNotFound
	}
	if err != nil {
		return sealer{}, err
	}
	return s.resolve(conversation, keySealed)
}

// Each sealed value is bound to the row and column it was written to, so a
// sealed value moved to another row, or another column of its own, does
// not open there.
func messageBound(conversation string, id int64, column string) string {
	return "m|" + conversation + "|" + strconv.FormatInt(id, 10) + "|" + column
}

func titleBound(conversation string) string { return "c|" + conversation + "|title" }

func proposalBound(id int64, column string) string {
	return "p|" + strconv.FormatInt(id, 10) + "|" + column
}

// seal returns what to store for a value: the text itself for a person
// with no key, and otherwise the sealed bytes. An empty value is stored
// empty.
func (k sealer) seal(text, bound string) (any, error) {
	if text == "" || k.clear {
		return text, nil
	}
	if k.key == nil {
		return nil, ErrLocked
	}
	return seal.Seal(k.key, []byte(text), bound)
}

// sealNullable is seal for a column that holds NULL when there is nothing.
func (k sealer) sealNullable(text, bound string) (any, error) {
	if text == "" {
		return nil, nil
	}
	return k.seal(text, bound)
}

// stored is a value as it came out of a column that may hold sealed text:
// TEXT in the clear, a BLOB sealed, or NULL.
type stored struct {
	text   string
	sealed []byte
}

// Scan implements sql.Scanner.
func (v *stored) Scan(src any) error {
	*v = stored{}
	switch x := src.(type) {
	case nil:
	case string:
		v.text = x
	case []byte:
		// The driver's bytes are only good until the next row.
		v.sealed = append([]byte(nil), x...)
	default:
		return fmt.Errorf("a stored value of type %T", src)
	}
	return nil
}

// open returns the text of a stored value.
func (k sealer) open(v stored, bound string) (string, error) {
	if len(v.sealed) == 0 {
		if k.strict && v.text != "" {
			return "", ErrPlanted
		}
		return v.text, nil
	}
	if k.key == nil {
		return "", ErrLocked
	}
	plain, err := seal.Open(k.key, v.sealed, bound)
	if err != nil {
		return "", fmt.Errorf("a sealed value does not open where it was found (%s): %w", strings.SplitN(bound, "|", 2)[0], err)
	}
	return string(plain), nil
}

// ---- search ----

// The search index is a database in memory, built from what the key opens
// the first time its person searches after unlocking, kept up as they
// write, and thrown away when the key goes. Nothing of it is on disk.
type index struct {
	mu sync.Mutex
	db *sql.DB
}

func (s *Store) dropIndex() {
	s.index.mu.Lock()
	defer s.index.mu.Unlock()
	if s.index.db != nil {
		s.index.db.Close()
		s.index.db = nil
	}
}

// searchable says which messages a person would recognise as said: their
// own words and the replies that carried text. Tool output is left out,
// since a fetched web page is not something they said.
func searchable(role string) bool { return role == "user" || role == "assistant" }

// indexLocked returns the index, building it if this is the first search
// since the key arrived. The caller holds index.mu.
func (s *Store) indexLocked() (*sql.DB, error) {
	if s.index.db != nil {
		return s.index.db, nil
	}
	if !s.Unlocked() {
		return nil, ErrLocked
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	// A database in memory belongs to its connection, so there is one.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE VIRTUAL TABLE said USING fts5(content, conversation UNINDEXED)`); err != nil {
		db.Close()
		return nil, err
	}
	type row struct {
		id           int64
		conversation string
		content      stored
		keySealed    []byte
	}
	var all []row
	rows, err := s.db.Query(`SELECT m.id, m.conversation, m.content, c.key_sealed FROM messages m
		JOIN conversations c ON c.id = m.conversation
		WHERE m.role IN ('user','assistant') AND m.content <> '' AND m.compaction = 0 AND c.disposable = 0`)
	if err != nil {
		db.Close()
		return nil, err
	}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.conversation, &r.content, &r.keySealed); err != nil {
			rows.Close()
			db.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		db.Close()
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, err
	}
	for _, r := range all {
		k, err := s.resolve(r.conversation, r.keySealed)
		var text string
		if err == nil {
			text, err = k.open(r.content, messageBound(r.conversation, r.id, "content"))
		}
		if err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO said (rowid, content, conversation) VALUES (?, ?, ?)`, r.id, text, r.conversation); err != nil {
			tx.Rollback()
			db.Close()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		return nil, err
	}
	s.index.db = db
	return db, nil
}

// indexSaid adds one message to the index, if there is one. A message
// written before the first search is picked up when the index is built.
func (s *Store) indexSaid(id int64, conversation, role, content string) {
	if !searchable(role) || content == "" {
		return
	}
	s.index.mu.Lock()
	defer s.index.mu.Unlock()
	if s.index.db == nil {
		return
	}
	// The build may have read this message already.
	if _, err := s.index.db.Exec(`INSERT OR REPLACE INTO said (rowid, content, conversation) VALUES (?, ?, ?)`, id, content, conversation); err != nil {
		// An index that cannot be kept up is rebuilt at the next search.
		s.index.db.Close()
		s.index.db = nil
	}
}

// unindex takes a conversation out of the index, or everything when
// conversation is empty.
func (s *Store) unindex(conversation string) {
	s.index.mu.Lock()
	defer s.index.mu.Unlock()
	if s.index.db == nil {
		return
	}
	var err error
	if conversation == "" {
		_, err = s.index.db.Exec(`DELETE FROM said`)
	} else {
		_, err = s.index.db.Exec(`DELETE FROM said WHERE conversation = ?`, conversation)
	}
	if err != nil {
		s.index.db.Close()
		s.index.db = nil
	}
}

// ---- what was written before there was a key ----

// The columns that hold what is sealed. A value in one of them that is
// TEXT and not empty was written in the clear.
const (
	clearMessages = `(typeof(content) = 'text' AND content <> '') OR typeof(tool_calls) = 'text'
		OR typeof(tool_call_id) = 'text' OR typeof(name) = 'text'`
	clearProposals = `typeof(name) = 'text' OR typeof(prompt) = 'text' OR (typeof(script) = 'text' AND script <> '')`
	clearTitles    = `typeof(title) = 'text' AND title <> ''`
	clearSecrets   = `typeof(value) = 'text'`
	clearPictures  = `typeof(key) = 'text' OR (typeof(origin) = 'text' AND origin <> '')`
)

// ClearRemains reports whether anything a person said is still on disk in
// the clear: they said it before they had a key, and have not unlocked
// since. It needs no key to answer.
func (s *Store) ClearRemains() (bool, error) {
	var found bool
	err := s.db.QueryRow(`SELECT
		EXISTS (SELECT 1 FROM messages WHERE ` + clearMessages + `)
		OR EXISTS (SELECT 1 FROM conversations WHERE ` + clearTitles + `)
		OR EXISTS (SELECT 1 FROM task_proposals WHERE ` + clearProposals + `)
		OR EXISTS (SELECT 1 FROM secrets WHERE ` + clearSecrets + `)
		OR EXISTS (SELECT 1 FROM pictures WHERE ` + clearPictures + `)`).Scan(&found)
	return found, err
}

// sealBatch is how many rows are read into memory at a time while sealing
// what is already there.
const sealBatch = 500

// SealInPlace seals everything this person said before they had a key, and
// then writes the database out afresh, as deleting does: the rows that held
// the text were rewritten, and the pages they were on would otherwise go on
// holding it. It is called when the key arrives and does nothing when
// nothing is in the clear, which is every time but the first.
//
// It is one transaction: a box that stops halfway has sealed nothing, and
// does it all at the next unlock.
//
// It also binds again each secret that was sealed before a secret was bound
// to what it is for (secretBound).
//
// Once the Store is settled it does nothing: what is in the clear by then is
// not this person's writing, and is left to be refused where it is read.
func (s *Store) SealInPlace() (sealed int, err error) {
	data := s.sealer()
	if data.clear || data.strict {
		return 0, nil
	}
	if data.key == nil {
		return 0, ErrLocked
	}
	if err := s.rebindSecrets(data); err != nil {
		return 0, err
	}
	remains, err := s.ClearRemains()
	if err != nil || !remains {
		return 0, err
	}
	if _, err := s.db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// A run of a task made after its person had a key is sealed already,
	// with a key of its own; what is still in the clear was written before
	// there was any key, and takes the data key.
	type message struct {
		id                               int64
		conversation                     string
		content, calls, toolCallID, tool stored
	}
	for {
		rows, err := tx.Query(`SELECT id, conversation, content, tool_calls, tool_call_id, name FROM messages
			WHERE `+clearMessages+` ORDER BY id LIMIT ?`, sealBatch)
		if err != nil {
			return 0, err
		}
		var batch []message
		for rows.Next() {
			var m message
			if err := rows.Scan(&m.id, &m.conversation, &m.content, &m.calls, &m.toolCallID, &m.tool); err != nil {
				rows.Close()
				return 0, err
			}
			batch = append(batch, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if len(batch) == 0 {
			break
		}
		for _, m := range batch {
			// A value already sealed is written back as it is.
			again := func(v stored, column string, nullable bool) (any, error) {
				if len(v.sealed) != 0 {
					return v.sealed, nil
				}
				if nullable {
					return data.sealNullable(v.text, messageBound(m.conversation, m.id, column))
				}
				return data.seal(v.text, messageBound(m.conversation, m.id, column))
			}
			content, err := again(m.content, "content", false)
			if err != nil {
				return 0, err
			}
			calls, err := again(m.calls, "tool_calls", true)
			if err != nil {
				return 0, err
			}
			toolCallID, err := again(m.toolCallID, "tool_call_id", true)
			if err != nil {
				return 0, err
			}
			tool, err := again(m.tool, "name", true)
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`UPDATE messages SET content = ?, tool_calls = ?, tool_call_id = ?, name = ? WHERE id = ?`,
				content, calls, toolCallID, tool, m.id); err != nil {
				return 0, err
			}
			sealed++
		}
	}

	type row struct {
		id   string
		n    int64
		a, b stored
	}
	collect := func(query string, scan func(*sql.Rows, *row) error) ([]row, error) {
		rows, err := tx.Query(query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := scan(rows, &r); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	titles, err := collect(`SELECT id, title FROM conversations WHERE `+clearTitles,
		func(rows *sql.Rows, r *row) error { return rows.Scan(&r.id, &r.a) })
	if err != nil {
		return 0, err
	}
	for _, r := range titles {
		title, err := data.seal(r.a.text, titleBound(r.id))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE conversations SET title = ? WHERE id = ?`, title, r.id); err != nil {
			return 0, err
		}
		sealed++
	}
	proposals, err := collect(`SELECT id, name, prompt FROM task_proposals WHERE `+clearProposals,
		func(rows *sql.Rows, r *row) error { return rows.Scan(&r.n, &r.a, &r.b) })
	if err != nil {
		return 0, err
	}
	for _, r := range proposals {
		// Its script has a column of its own, sealed apart.
		var script stored
		if err := tx.QueryRow(`SELECT script FROM task_proposals WHERE id = ?`, r.n).Scan(&script); err != nil {
			return 0, err
		}
		if len(script.sealed) == 0 && script.text != "" {
			text, err := data.seal(script.text, proposalBound(r.n, "script"))
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`UPDATE task_proposals SET script = ? WHERE id = ?`, text, r.n); err != nil {
				return 0, err
			}
		}
		var name, prompt any = r.a.sealed, r.b.sealed
		if len(r.a.sealed) == 0 {
			if name, err = data.seal(r.a.text, proposalBound(r.n, "name")); err != nil {
				return 0, err
			}
		}
		if len(r.b.sealed) == 0 {
			if prompt, err = data.seal(r.b.text, proposalBound(r.n, "prompt")); err != nil {
				return 0, err
			}
		}
		if _, err := tx.Exec(`UPDATE task_proposals SET name = ?, prompt = ? WHERE id = ?`, name, prompt, r.n); err != nil {
			return 0, err
		}
		sealed++
	}
	// A secret kept before its person had a key.
	kept, err := s.secretRows(tx, `WHERE `+clearSecrets)
	if err != nil {
		return 0, err
	}
	for _, x := range kept {
		value, err := data.seal(x.value.text, secretBound(x.Secret))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE secrets SET value = ? WHERE id = ?`, value, x.ID); err != nil {
			return 0, err
		}
		sealed++
	}
	// The keys of pictures sent before their person had one. The files were
	// sealed from the start and stay as they are.
	var conversations []string
	pictures, err := collect(`SELECT id, conversation, key, origin FROM pictures WHERE `+clearPictures,
		func(rows *sql.Rows, r *row) error {
			var conversation string
			err := rows.Scan(&r.id, &conversation, &r.a, &r.b)
			conversations = append(conversations, conversation)
			return err
		})
	if err != nil {
		return 0, err
	}
	for i, r := range pictures {
		var key, origin any = r.a.sealed, r.b.sealed
		if len(r.a.sealed) == 0 {
			if key, err = data.seal(r.a.text, pictureBound(conversations[i], r.id, "key")); err != nil {
				return 0, err
			}
		}
		if len(r.b.sealed) == 0 {
			if origin, err = data.seal(r.b.text, pictureBound(conversations[i], r.id, "origin")); err != nil {
				return 0, err
			}
		}
		if _, err := tx.Exec(`UPDATE pictures SET key = ?, origin = ? WHERE id = ?`, key, origin, r.id); err != nil {
			return 0, err
		}
		sealed++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	// See DeleteConversation for why both, and why neither failing undoes
	// what was done.
	_, _ = s.db.Exec(`VACUUM`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return sealed, nil
}
