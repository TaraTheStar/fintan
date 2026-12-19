// SPDX-License-Identifier: AGPL-3.0-or-later

// Package person is one person's store: their personas, conversations,
// reminders and notices in one database, and beside it their memory in bank
// files and the pictures of their conversations. Everything the box holds
// for a person is under one directory, and a Store opens exactly one such
// directory, so no query written here can reach anybody else.
//
// Time is stored as RFC 3339 UTC text. Turning an instant into a wall clock
// is the page's job.
package person

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	azstore "github.com/TaraTheStar/azoth/store"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/box"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is one person's directory, open.
type Store struct {
	db    *sql.DB
	dir   string
	banks *bank.Registry
	now   func() time.Time

	keys  keyring
	index index
}

// Open opens (creating if needed) the person directory at dir.
func Open(dir string) (*Store, error) {
	db, err := azstore.Open(filepath.Join(dir, "person.db"))
	if err != nil {
		return nil, err
	}
	if err := azstore.Migrate(db, migrationFS, "migrations"); err != nil {
		db.Close()
		return nil, err
	}
	// One connection, so a turn appending messages and a page listing
	// conversations queue behind each other instead of meeting a lock.
	db.SetMaxOpenConns(1)
	// Have the database write zeros over whatever it frees, so that a
	// deleted conversation's words do not sit in the file until something
	// happens to be written over them. It has to be on while rows are
	// written as well as when they are deleted: moving rows between pages
	// frees space too. It is a setting of the connection, which is why it
	// follows the line above.
	if _, err := db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{
		db:    db,
		dir:   dir,
		banks: bank.NewRegistry(filepath.Join(dir, "memory")),
		now:   time.Now,
	}
	if err := s.purgeDisposables(); err != nil {
		s.Close()
		return nil, fmt.Errorf("delete the disposable conversations of the last run: %w", err)
	}
	if err := s.sweepPictures(); err != nil {
		s.Close()
		return nil, fmt.Errorf("remove pictures no message has: %w", err)
	}
	return s, nil
}

// Close closes the database and every open memory file.
func (s *Store) Close() error {
	s.Lock()
	err := s.banks.Close()
	if cerr := s.db.Close(); err == nil {
		err = cerr
	}
	return err
}

// Dir returns the directory this store was opened from.
func (s *Store) Dir() string { return s.dir }

// SetClock replaces the clock. For tests.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339) }

func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339, v)
	return t
}

// ErrNotFound is returned when the named row does not exist.
var ErrNotFound = errors.New("not found")

// ---- personas ----

// Persona is a character and the memory it writes. What it may do is the same
// for every persona until grants exist.
type Persona struct {
	ID        string
	Name      string
	Character string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// MaxCharacterLen bounds a persona's character. It rides at the front of
// every request under that persona, so its size is paid on every turn.
const MaxCharacterLen = 8000

func cleanCharacter(character string) (string, error) {
	character = strings.TrimSpace(character)
	if len(character) > MaxCharacterLen {
		return "", refuse("the character is longer than %d bytes", MaxCharacterLen)
	}
	return character, nil
}

// CreatePersona adds a persona. Its memory file is created on first use.
func (s *Store) CreatePersona(name, character string) (Persona, error) {
	name, err := box.CleanName("the persona's name", name)
	if err != nil {
		return Persona{}, refused(err)
	}
	if character, err = cleanCharacter(character); err != nil {
		return Persona{}, err
	}
	now := s.stamp()
	p := Persona{ID: box.NewID(), Name: name, Character: character, CreatedAt: parseTime(now), UpdatedAt: parseTime(now)}
	_, err = s.db.Exec(`INSERT INTO personas (id, name, character, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Character, now, now)
	return p, err
}

// UpdatePersona rewrites a persona's name and character.
func (s *Store) UpdatePersona(id, name, character string) (Persona, error) {
	name, err := box.CleanName("the persona's name", name)
	if err != nil {
		return Persona{}, refused(err)
	}
	if character, err = cleanCharacter(character); err != nil {
		return Persona{}, err
	}
	res, err := s.db.Exec(`UPDATE personas SET name = ?, character = ?, updated_at = ? WHERE id = ?`,
		name, character, s.stamp(), id)
	if err != nil {
		return Persona{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Persona{}, ErrNotFound
	}
	return s.Persona(id)
}

// Persona returns one persona by id.
func (s *Store) Persona(id string) (Persona, error) {
	var p Persona
	var created, updated string
	err := s.db.QueryRow(`SELECT id, name, character, created_at, updated_at FROM personas WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Character, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Persona{}, ErrNotFound
	}
	if err != nil {
		return Persona{}, err
	}
	p.CreatedAt, p.UpdatedAt = parseTime(created), parseTime(updated)
	return p, nil
}

// Personas lists the person's personas, oldest first.
func (s *Store) Personas() ([]Persona, error) {
	rows, err := s.db.Query(`SELECT id, name, character, created_at, updated_at FROM personas ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Persona
	for rows.Next() {
		var p Persona
		var created, updated string
		if err := rows.Scan(&p.ID, &p.Name, &p.Character, &created, &updated); err != nil {
			return nil, err
		}
		p.CreatedAt, p.UpdatedAt = parseTime(created), parseTime(updated)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- memory ----

// AboutBank is the one memory every persona of a person reads and none
// writes. Only the person writes it, from the page.
const AboutBank = "about"

// PersonaBank names the memory file a persona writes. Persona ids are hex, so
// the prefix cannot collide with AboutBank.
func PersonaBank(persona string) string { return "p-" + persona }

// Memory returns the bank set a conversation under persona holds: it reads
// the persona's own memory and the person's "about me", and writes only the
// persona's own.
//
// This is the whole of the binding. A set is all a tool is ever handed, so a
// persona can reach no sibling's memory and cannot write "about me", which
// every sibling reads.
func (s *Store) Memory(persona string) (*bank.Set, error) {
	if _, err := s.Persona(persona); err != nil {
		return nil, fmt.Errorf("persona %q: %w", persona, err)
	}
	own := PersonaBank(persona)
	return s.banks.Set([]string{own, AboutBank}, own)
}

// About returns the person's "about me" memory, for the page that edits it.
func (s *Store) About() (*bank.Bank, error) { return s.banks.Get(AboutBank) }

// PersonaMemory returns one persona's own memory, for the page where its
// person reads and prunes it.
func (s *Store) PersonaMemory(persona string) (*bank.Bank, error) {
	if _, err := s.Persona(persona); err != nil {
		return nil, fmt.Errorf("persona %q: %w", persona, err)
	}
	return s.banks.Get(PersonaBank(persona))
}
