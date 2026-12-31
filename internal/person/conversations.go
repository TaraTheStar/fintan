// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
)

// Conversation is one chat as a list shows it.
type Conversation struct {
	ID        string
	Persona   string
	Title     string
	CreatedAt time.Time
	// EndedAt is zero while the conversation is open. Once set the
	// conversation is finished and read-only.
	EndedAt time.Time
	// Task is the task this conversation is a run of, or zero.
	Task int64
	// Model is the model that answers, by its name at the endpoint. Empty
	// is the box's default.
	Model string
	// Disposable marks a conversation that keeps nothing: no tools, not
	// searched, deleted when ended or left idle.
	Disposable bool
	// Outcome is how a run of a task ended; see the Run constants.
	Outcome      string
	LastActivity time.Time // newest message's time, or CreatedAt if none
	Turns        int       // user turns plus replies that carried text
	Preview      string    // newest human-visible line, whole; the page clips
}

// Ended reports whether the conversation is finished.
func (c Conversation) Ended() bool { return !c.EndedAt.IsZero() }

// ErrEnded is returned when something tries to add to a finished
// conversation.
var ErrEnded = errors.New("this conversation is finished and can no longer be added to")

// NewConversation opens a conversation under a persona. The persona is named
// here, once, and nothing changes it afterwards.
func (s *Store) NewConversation(persona string) (Conversation, error) {
	return s.newConversation(persona, false)
}

// NewDisposableConversation opens a conversation that keeps nothing. It is
// disposable from the start and stays so: one that could be made disposable
// later would be a way to delete an ordinary conversation without the touch
// deleting takes.
func (s *Store) NewDisposableConversation(persona string) (Conversation, error) {
	return s.newConversation(persona, true)
}

func (s *Store) newConversation(persona string, disposable bool) (Conversation, error) {
	if _, err := s.Persona(persona); err != nil {
		return Conversation{}, fmt.Errorf("persona %q: %w", persona, err)
	}
	now := s.stamp()
	c := Conversation{ID: box.NewID(), Persona: persona, Disposable: disposable, CreatedAt: parseTime(now), LastActivity: parseTime(now)}
	if disposable {
		s.newVolatileKey(c.ID)
	}
	if _, err := s.db.Exec(`INSERT INTO conversations (id, persona, disposable, created_at) VALUES (?, ?, ?, ?)`, c.ID, persona, disposable, now); err != nil {
		s.ForgetWorkingKey(c.ID)
		return Conversation{}, err
	}
	return c, nil
}

// purgeDisposables deletes every disposable conversation found when the
// store is opened. Each was sealed with a key that lived only in the
// process that wrote it, so none can be read again, by anybody.
func (s *Store) purgeDisposables() error {
	rows, err := s.db.Query(`SELECT id FROM conversations WHERE disposable = 1`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.DeleteConversation(id); err != nil {
			return err
		}
	}
	return nil
}

// ConversationDisposable reports whether a conversation keeps nothing.
func (s *Store) ConversationDisposable(id string) (bool, error) {
	var d bool
	err := s.db.QueryRow(`SELECT disposable FROM conversations WHERE id = ?`, id).Scan(&d)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return d, err
}

// saidSomething is whether a message m has anything in it to show: words, or
// a picture sent with none.
const saidSomething = `(m.content <> '' OR EXISTS (SELECT 1 FROM message_pictures mp WHERE mp.message = m.id))`

// The preview is the newest line a person would recognise. Its row id comes
// with it, since a sealed line opens only as the row it was written to.
const conversationSelect = `
	SELECT c.id, c.persona, c.key_sealed, c.title, c.task, c.outcome, c.model, c.disposable, c.created_at, c.ended_at,
	       COALESCE(MAX(m.created_at), c.created_at) AS last_at,
	       COUNT(CASE WHEN m.role IN ('user','assistant') AND ` + saidSomething + ` AND m.compaction = 0 THEN 1 END) AS turns,
	       (SELECT m.id FROM messages m
	          WHERE m.conversation = c.id AND m.role IN ('user','assistant') AND ` + saidSomething + ` AND m.compaction = 0
	          ORDER BY m.id DESC LIMIT 1) AS preview_id,
	       (SELECT m.content FROM messages m
	          WHERE m.conversation = c.id AND m.role IN ('user','assistant') AND ` + saidSomething + ` AND m.compaction = 0
	          ORDER BY m.id DESC LIMIT 1) AS preview
	FROM conversations c
	LEFT JOIN messages m ON m.conversation = c.id`

func (s *Store) scanConversation(sc interface{ Scan(...any) error }) (Conversation, error) {
	var c Conversation
	var created, lastAt string
	var ended sql.NullString
	var previewID sql.NullInt64
	var title, preview stored
	var keySealed []byte
	if err := sc.Scan(&c.ID, &c.Persona, &keySealed, &title, &c.Task, &c.Outcome, &c.Model, &c.Disposable, &created, &ended, &lastAt, &c.Turns, &previewID, &preview); err != nil {
		return Conversation{}, err
	}
	c.CreatedAt, c.LastActivity = parseTime(created), parseTime(lastAt)
	if ended.Valid {
		c.EndedAt = parseTime(ended.String)
	}
	k, err := s.resolve(c.ID, keySealed)
	if err != nil {
		return Conversation{}, err
	}
	if c.Title, err = k.open(title, titleBound(c.ID)); err != nil {
		return Conversation{}, err
	}
	if c.Preview, err = k.open(preview, messageBound(c.ID, previewID.Int64, "content")); err != nil {
		return Conversation{}, err
	}
	if previewID.Valid && c.Preview == "" {
		c.Preview = PictureLine
	}
	return c, nil
}

// Conversation returns one conversation by id.
func (s *Store) Conversation(id string) (Conversation, error) {
	c, err := s.scanConversation(s.db.QueryRow(conversationSelect+` WHERE c.id = ? GROUP BY c.id`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	return c, err
}

// ConversationState is what the box needs to know about a conversation to
// look after it, all of which it can read without its person's key.
type ConversationState struct {
	ID           string
	Persona      string
	Task         int64
	Disposable   bool
	Ended        bool
	Outcome      string // how a run of a task ended
	Model        string // empty for the default
	LastActivity time.Time
	// ContainerUsed is when its container was last used, and zero when it
	// has none.
	ContainerUsed time.Time
}

// ConversationStates lists every conversation as the box sees it with the
// key away: when it was last added to, and what kind it is.
func (s *Store) ConversationStates() ([]ConversationState, error) {
	return s.conversationStates(``)
}

// ConversationState is ConversationStates for one conversation.
func (s *Store) ConversationState(id string) (ConversationState, error) {
	out, err := s.conversationStates(`WHERE c.id = ?`, id)
	if err == nil && len(out) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return ConversationState{}, err
	}
	return out[0], nil
}

func (s *Store) conversationStates(where string, args ...any) ([]ConversationState, error) {
	rows, err := s.db.Query(`SELECT c.id, c.persona, c.task, c.disposable, c.ended_at IS NOT NULL, c.outcome, c.model,
			COALESCE(MAX(m.created_at), c.created_at), c.container_used_at
		FROM conversations c LEFT JOIN messages m ON m.conversation = c.id
		`+where+` GROUP BY c.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationState
	for rows.Next() {
		var c ConversationState
		var last string
		var used sql.NullString
		if err := rows.Scan(&c.ID, &c.Persona, &c.Task, &c.Disposable, &c.Ended, &c.Outcome, &c.Model, &last, &used); err != nil {
			return nil, err
		}
		if used.Valid {
			c.ContainerUsed = parseTime(used.String)
		}
		c.LastActivity = parseTime(last)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Conversations lists every conversation, most recently active first.
func (s *Store) Conversations() ([]Conversation, error) {
	rows, err := s.db.Query(conversationSelect + ` GROUP BY c.id ORDER BY last_at DESC, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		c, err := s.scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConversationPersona reports the persona a conversation was opened under and
// whether it has been ended. It is the read the conversation loop makes
// before it binds memory, so it is kept to exactly the two facts that
// decides.
func (s *Store) ConversationPersona(id string) (persona string, ended bool, err error) {
	var endedAt sql.NullString
	err = s.db.QueryRow(`SELECT persona, ended_at FROM conversations WHERE id = ?`, id).Scan(&persona, &endedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrNotFound
	}
	return persona, endedAt.Valid, err
}

// ConversationModel reports the model a conversation is answered by; empty
// is the box's default.
func (s *Store) ConversationModel(id string) (string, error) {
	var model string
	err := s.db.QueryRow(`SELECT model FROM conversations WHERE id = ?`, id).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return model, err
}

// SetConversationModel changes the model an open conversation is answered
// by. A run of a task keeps the default: it runs with nobody there to have
// chosen anything else.
func (s *Store) SetConversationModel(id, model string) error {
	res, err := s.db.Exec(`UPDATE conversations SET model = ? WHERE id = ? AND ended_at IS NULL AND task = 0`, model, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		c, err := s.Conversation(id)
		if err != nil {
			return err
		}
		if c.Ended() {
			return ErrEnded
		}
		return refuse("a run of a task uses the box's default model")
	}
	return nil
}

// EndConversation finishes a conversation. From here it is read-only: this is
// the state sealing will attach to, so nothing reopens it.
func (s *Store) EndConversation(id string) error {
	res, err := s.db.Exec(`UPDATE conversations SET ended_at = ? WHERE id = ? AND ended_at IS NULL`, s.stamp(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, _, err := s.ConversationPersona(id); err != nil {
			return err
		}
		// Already ended: ending twice is not an error worth reporting.
	}
	return nil
}

// MaxTitleLen bounds a conversation's title.
const MaxTitleLen = 120

// SetTitle names a conversation. A title is a label for a list and may be
// changed after the conversation is finished.
func (s *Store) SetTitle(id, title string) error {
	title = strings.Join(strings.Fields(title), " ")
	if len(title) > MaxTitleLen {
		title = strings.ToValidUTF8(title[:MaxTitleLen], "")
	}
	k, err := s.sealerFor(id)
	if err != nil {
		return err
	}
	sealed, err := k.seal(title, titleBound(id))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE conversations SET title = ? WHERE id = ?`, sealed, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteConversation removes a conversation, its messages and pictures, and
// what its persona remembered from it. Someone who deletes a chat expects it
// to be gone, and each memory record names the conversation it came from.
//
// The memory goes first. If the box stops between the two steps, what is left
// is a conversation whose memories are gone, which a second delete finishes;
// the other order would leave memories nothing points at.
func (s *Store) DeleteConversation(id string) error {
	persona, _, err := s.ConversationPersona(id)
	if err != nil {
		return err
	}
	mem, err := s.banks.Get(PersonaBank(persona))
	if err != nil {
		return err
	}
	if _, err := mem.RemoveOrigin(Origin(id)); err != nil {
		return err
	}
	// Said again here because it is a setting of the connection, and a
	// connection the driver replaced would have lost it. See Open.
	if _, err := s.db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pictures, err := pictureIDs(tx, id)
	if err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM message_pictures WHERE picture IN (SELECT id FROM pictures WHERE conversation = ?)`,
		`DELETE FROM pictures WHERE conversation = ?`,
		`DELETE FROM messages WHERE conversation = ?`,
		`DELETE FROM reminders WHERE conversation = ?`,
		`DELETE FROM notices WHERE conversation = ?`,
		`DELETE FROM task_proposals WHERE conversation = ?`,
		`DELETE FROM conversation_hosts WHERE conversation = ?`,
		`DELETE FROM host_asks WHERE conversation = ?`,
		`DELETE FROM forget_asks WHERE conversation = ?`,
		`DELETE FROM conversation_secrets WHERE conversation = ?`,
		`DELETE FROM conversations WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// After the rows, which hold what opens them.
	s.removePictures(pictures)
	// The rows are gone, and the database has zeroed what it freed, but
	// that is not all of it: rows are copied about within a page as others
	// come and go, and the copies left in the gaps are nobody's to zero.
	// Writing the database out afresh carries over only what is still in
	// it. Then the log beside it, which holds the pages as they were, is
	// folded in and cut to nothing.
	//
	// Neither failing is a reason to say the delete failed: the
	// conversation is gone from everything that reads the database, and
	// the next delete does this again.
	_, _ = s.db.Exec(`VACUUM`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	s.unindex(id)
	s.ForgetWorkingKey(id)
	return nil
}

// DeleteSealed removes everything that was sealed to this person's key:
// every conversation with what was granted and proposed in it, and every
// secret. It is what starting again does for a person whose key nothing can
// open, when all of it is unreadable anyway. A secret left behind would
// hold its name for ever and fail whatever it was given to.
//
// What was remembered stays, and so do reminders and notices, which lose
// the conversation they pointed at. A task stays too. Its copy of a secret
// goes as it does when the secret is removed, so that nothing goes on using
// one its person can no longer see or take away.
func (s *Store) DeleteSealed() error {
	if _, err := s.db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pictures, err := pictureIDs(tx, "")
	if err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM message_pictures`,
		`DELETE FROM pictures`,
		`DELETE FROM messages`,
		`DELETE FROM task_proposals`,
		`DELETE FROM conversation_hosts`,
		`DELETE FROM host_asks`,
		`DELETE FROM forget_asks`,
		`DELETE FROM conversation_secrets`,
		`DELETE FROM secrets`,
		`UPDATE task_secrets SET value = NULL`,
		`UPDATE reminders SET conversation = ''`,
		`UPDATE notices SET conversation = ''`,
		`DELETE FROM conversations`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.removePictures(pictures)
	// As DeleteConversation does, and for its reasons.
	_, _ = s.db.Exec(`VACUUM`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	s.unindex("")
	s.forgetWorkingKeys()
	return nil
}

// Origin is the provenance a conversation stamps on what it remembers.
func Origin(conversation string) string { return "conv:" + conversation }

// ---- messages ----

// Message mirrors one message row as the conversation loop replays it.
type Message struct {
	// ID is the row id, set on read and by AppendMessage. Compaction uses it
	// to say which stored message its summary reaches.
	ID         int64
	Role       string
	Content    string
	ToolCalls  json.RawMessage // nil unless an assistant message with tool calls
	ToolCallID string
	Name       string
	// Model is what the page called the model that wrote an answer. It is
	// kept beside the answer, not replayed to any model.
	Model string
	// Pictures are those of the conversation that this message holds.
	Pictures []Picture
	// At is when it was written, set on read.
	At time.Time
}

// AppendMessage persists one message and returns its row id. A finished
// conversation refuses it: the check and the insert are one transaction, so
// a turn still running when its person ends the conversation cannot slip a
// message in behind the end.
//
// The message may show pictures the conversation already has, by naming them
// in m.Pictures. AppendWithPictures is how it gets a new one.
func (s *Store) AppendMessage(conversation string, m Message) (int64, error) {
	m, err := s.AppendWithPictures(conversation, m, nil)
	return m.ID, err
}

// AppendWithPictures is AppendMessage for a message that brings new pictures.
// It returns the message as it was kept, with each picture's number. The
// message and its pictures are kept together or not at all.
func (s *Store) AppendWithPictures(conversation string, m Message, pics []NewPicture) (Message, error) {
	kept, err := s.writePictures(conversation, pics)
	if err != nil {
		return Message{}, err
	}
	var all []Picture
	id, err := s.appendRow(conversation, 0, func(k sealer, id int64) (map[string]any, error) {
		cols := map[string]any{}
		var err error
		if cols["content"], err = k.seal(m.Content, messageBound(conversation, id, "content")); err != nil {
			return nil, err
		}
		if cols["tool_calls"], err = k.sealNullable(string(m.ToolCalls), messageBound(conversation, id, "tool_calls")); err != nil {
			return nil, err
		}
		if cols["tool_call_id"], err = k.sealNullable(m.ToolCallID, messageBound(conversation, id, "tool_call_id")); err != nil {
			return nil, err
		}
		if cols["name"], err = k.sealNullable(m.Name, messageBound(conversation, id, "name")); err != nil {
			return nil, err
		}
		return cols, nil
	}, func(tx *sql.Tx, k sealer, id int64) (err error) {
		all, err = s.addPictures(tx, k, conversation, id, m.Pictures, kept)
		return err
	}, m.Role, m.Model)
	if err != nil {
		s.removePictures(keptIDs(kept))
		return Message{}, err
	}
	if disposable, derr := s.ConversationDisposable(conversation); derr == nil && !disposable {
		s.indexSaid(id, conversation, m.Role, m.Content)
	}
	m.ID, m.Pictures = id, all
	return m, nil
}

// appendRow adds a row to a conversation that is still open. The row is
// made first and filled in second, inside one transaction: what is sealed
// is bound to the row's id, which exists only once the row does. also, when
// set, writes what goes with the row in the same transaction.
func (s *Store) appendRow(conversation string, compaction int64, fill func(sealer, int64) (map[string]any, error), also func(*sql.Tx, sealer, int64) error, role, model string) (int64, error) {
	k, err := s.sealerFor(conversation)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO messages (conversation, role, model, compaction, created_at)
		 SELECT id, ?, ?, ?, ? FROM conversations WHERE id = ? AND ended_at IS NULL`,
		role, model, compaction, s.stamp(), conversation)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM conversations WHERE id = ?`, conversation).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		} else if err != nil {
			return 0, err
		}
		return 0, ErrEnded
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	cols, err := fill(k, id)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE messages SET content = ?, tool_calls = ?, tool_call_id = ?, name = ? WHERE id = ?`,
		cols["content"], cols["tool_calls"], cols["tool_call_id"], cols["name"], id); err != nil {
		return 0, err
	}
	if also != nil {
		if err := also(tx, k, id); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// AppendCompaction records a compaction boundary: one summary of the turns up
// to and including message id covers, written when the replayed context
// outgrew the model's window. An empty summary is a clear.
//
// The row is role 'system', so Transcript leaves it out: the person reads the
// whole history, the model replays a bounded one. This is the only writer of
// messages.compaction and Messages is the only reader.
func (s *Store) AppendCompaction(conversation, summary string, covers int64) error {
	if covers <= 0 {
		return fmt.Errorf("compaction boundary must cover at least one message")
	}
	_, err := s.appendRow(conversation, covers, func(k sealer, id int64) (map[string]any, error) {
		content, err := k.seal(summary, messageBound(conversation, id, "content"))
		return map[string]any{"content": content}, err
	}, nil, "system", "")
	return err
}

// LastMessageID reports the id of the most recent message in a conversation,
// or 0 when it has none.
func (s *Store) LastMessageID(conversation string) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(id) FROM messages WHERE conversation = ?`, conversation).Scan(&id)
	return id.Int64, err
}

// Messages returns the conversation the model replays: the newest compaction
// summary, if there is one, followed by every ordinary message it does not
// already cover. Transcript is the human read, and the two deliberately
// disagree after a compaction. Neither deletes anything.
func (s *Store) Messages(conversation string) ([]Message, error) {
	k, err := s.sealerFor(conversation)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var summaryID, covers int64
	var sealedSummary stored
	err = s.db.QueryRow(
		`SELECT id, content, compaction FROM messages
		 WHERE conversation = ? AND compaction > 0
		 ORDER BY id DESC LIMIT 1`, conversation).Scan(&summaryID, &sealedSummary, &covers)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	summary, err := k.open(sealedSummary, messageBound(conversation, summaryID, "content"))
	if err != nil {
		return nil, err
	}

	var out []Message
	// An empty summary is a clear: the context starts after covers and
	// carries nothing of what came before.
	if covers > 0 && summary != "" {
		out = append(out, Message{Role: "system", Content: summary})
	}
	rest, err := s.messagesAfter(k, conversation, covers)
	if err != nil {
		return nil, err
	}
	return append(out, rest...), nil
}

// Said returns every message of a conversation since its last clear, word for
// word, whether or not a summary has taken its place in what the model
// replays. A clear is its person asking for a fresh start, so nothing from
// before one is given.
func (s *Store) Said(conversation string) ([]Message, error) {
	k, err := s.sealerFor(conversation)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cleared int64
	if err := s.db.QueryRow(
		`SELECT COALESCE(MAX(compaction), 0) FROM messages
		 WHERE conversation = ? AND compaction > 0 AND content = ''`, conversation).Scan(&cleared); err != nil {
		return nil, err
	}
	return s.messagesAfter(k, conversation, cleared)
}

// messagesAfter reads the ordinary messages of a conversation that come after
// one, oldest first.
func (s *Store) messagesAfter(k sealer, conversation string, after int64) ([]Message, error) {
	pictures, err := s.picturesOf(k, conversation, after)
	if err != nil {
		return nil, err
	}
	var out []Message
	rows, err := s.db.Query(
		`SELECT id, role, content, tool_calls, tool_call_id, name, created_at
		 FROM messages
		 WHERE conversation = ? AND compaction = 0 AND id > ?
		 ORDER BY id`, conversation, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		var content, toolCalls, toolCallID, name stored
		var created string
		if err := rows.Scan(&m.ID, &m.Role, &content, &toolCalls, &toolCallID, &name, &created); err != nil {
			return nil, err
		}
		if m.Content, err = k.open(content, messageBound(conversation, m.ID, "content")); err != nil {
			return nil, err
		}
		calls, err := k.open(toolCalls, messageBound(conversation, m.ID, "tool_calls"))
		if err != nil {
			return nil, err
		}
		if calls != "" {
			m.ToolCalls = json.RawMessage(calls)
		}
		if m.ToolCallID, err = k.open(toolCallID, messageBound(conversation, m.ID, "tool_call_id")); err != nil {
			return nil, err
		}
		if m.Name, err = k.open(name, messageBound(conversation, m.ID, "name")); err != nil {
			return nil, err
		}
		m.At, m.Pictures = parseTime(created), pictures[m.ID]
		out = append(out, m)
	}
	return out, rows.Err()
}

// TranscriptMessage is one line of a conversation as its person reads it.
type TranscriptMessage struct {
	ID int64
	// Role is user, assistant, tool or cleared. A tool row is one call and
	// its result, so the page can show what the persona did between two
	// replies. A cleared row is a seam: the model's context starts after it.
	Role    string
	Content string
	// Tool names the tool for a tool row and is empty otherwise.
	Tool string
	// Model is what the page called the model that wrote an answer.
	Model string
	// Pictures are those sent with the line, or that the tool looked at.
	Pictures []Picture
	At       time.Time
}

// RoleCleared is the transcript's mark for a clear. It exists nowhere in the
// messages table, where the row is a compaction boundary with no summary.
const RoleCleared = "cleared"

// Transcript returns a page of a conversation as its person reads it, bounded
// by before (an exclusive message id; 0 means the latest page) and capped at
// limit. Results are oldest first, and more reports whether older messages
// remain.
//
// Summaries the model wrote for itself stay hidden: the turns they stand for
// are still on the page.
func (s *Store) Transcript(conversation string, before int64, limit int) ([]TranscriptMessage, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	k, err := s.sealerFor(conversation)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	pictures, err := s.picturesOf(k, conversation, 0)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.db.Query(
		`SELECT id, CASE WHEN compaction > 0 THEN ? ELSE role END, content, name, model, created_at
		 FROM messages m
		 WHERE conversation = ?
		   AND ((role IN ('user','assistant') AND `+saidSomething+` AND compaction = 0)
		        OR role = 'tool'
		        OR (compaction > 0 AND content = ''))
		   AND (? = 0 OR id < ?)
		 ORDER BY id DESC LIMIT ?`,
		RoleCleared, conversation, before, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var desc []TranscriptMessage
	for rows.Next() {
		var m TranscriptMessage
		var created string
		var content, name stored
		if err := rows.Scan(&m.ID, &m.Role, &content, &name, &m.Model, &created); err != nil {
			return nil, false, err
		}
		if m.Content, err = k.open(content, messageBound(conversation, m.ID, "content")); err != nil {
			return nil, false, err
		}
		if m.Tool, err = k.open(name, messageBound(conversation, m.ID, "name")); err != nil {
			return nil, false, err
		}
		m.At, m.Pictures = parseTime(created), pictures[m.ID]
		desc = append(desc, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(desc) > limit
	if more {
		desc = desc[:limit]
	}
	out := make([]TranscriptMessage, len(desc))
	for i, m := range desc {
		out[len(desc)-1-i] = m
	}
	return out, more, nil
}

// ---- search ----

// Hit is one line found by a search over what was said.
type Hit struct {
	Conversation string
	Persona      string
	Title        string
	Message      int64
	Role         string
	// Snippet is the matching passage with the matched words wrapped in
	// SnippetOpen and SnippetClose. They are control characters no message
	// can usefully contain, so the page can turn them into emphasis after
	// escaping everything else.
	Snippet string
	At      time.Time
}

// The marks a search snippet wraps a match in.
const (
	SnippetOpen  = "\x02"
	SnippetClose = "\x03"
)

// SearchMessages finds lines the person or a persona said, best match first.
// personas, when non-nil, limits the search to conversations under those
// personas; it is how a narrowed device is kept to what it may see. An empty
// non-nil slice therefore finds nothing.
//
// It needs the key: what is searched is an index of the opened text, held
// in memory.
func (s *Store) SearchMessages(query string, personas []string, limit int) ([]Hit, error) {
	match := ftsQuery(query)
	if match == "" {
		return nil, nil
	}
	if personas != nil && len(personas) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}
	allowed := map[string]bool{}
	for _, p := range personas {
		allowed[p] = true
	}

	// The index knows the words and which conversation they are in. Whose
	// persona that is, and what it is called, is the database's to say.
	type found struct {
		message      int64
		conversation string
		snippet      string
	}
	var all []found
	err := func() error {
		s.index.mu.Lock()
		defer s.index.mu.Unlock()
		idx, err := s.indexLocked()
		if err != nil {
			return err
		}
		rows, err := idx.Query(`SELECT rowid, conversation, snippet(said, 0, ?, ?, '…', 16) FROM said
			WHERE said MATCH ? ORDER BY bm25(said), rowid DESC`, SnippetOpen, SnippetClose, match)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f found
			if err := rows.Scan(&f.message, &f.conversation, &f.snippet); err != nil {
				return err
			}
			all = append(all, f)
		}
		return rows.Err()
	}()
	if err != nil {
		return nil, err
	}

	type about struct {
		persona, title string
		ok             bool
	}
	convs := map[string]about{}
	var out []Hit
	for _, f := range all {
		if len(out) == limit {
			break
		}
		c, seen := convs[f.conversation]
		if !seen {
			var title stored
			var keySealed []byte
			err := s.db.QueryRow(`SELECT persona, title, key_sealed FROM conversations WHERE id = ? AND disposable = 0`, f.conversation).Scan(&c.persona, &title, &keySealed)
			switch {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return nil, err
			default:
				k, err := s.resolve(f.conversation, keySealed)
				if err != nil {
					return nil, err
				}
				if c.title, err = k.open(title, titleBound(f.conversation)); err != nil {
					return nil, err
				}
				c.ok = true
			}
			convs[f.conversation] = c
		}
		if !c.ok || (personas != nil && !allowed[c.persona]) {
			continue
		}
		h := Hit{Conversation: f.conversation, Persona: c.persona, Title: c.title, Message: f.message, Snippet: f.snippet}
		var created string
		err := s.db.QueryRow(`SELECT role, created_at FROM messages WHERE id = ? AND conversation = ?`, f.message, f.conversation).Scan(&h.Role, &created)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		h.At = parseTime(created)
		out = append(out, h)
	}
	return out, nil
}

// ftsQuery turns what somebody typed into an FTS5 match expression: each word
// quoted, so punctuation and FTS operators in the input are searched for as
// text and cannot be a syntax error or a query the person did not mean. The
// last word is a prefix, since a search box is usually read mid-word.
func ftsQuery(query string) string {
	words := strings.FieldsFunc(query, func(r rune) bool {
		return r == '"' || r == '\'' || r == '*' || r <= ' ' || r == '(' || r == ')' || r == ':' || r == '^' || r == '-' || r == '+'
	})
	if len(words) == 0 {
		return ""
	}
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = `"` + w + `"`
	}
	parts[len(parts)-1] += "*"
	return strings.Join(parts, " ")
}
