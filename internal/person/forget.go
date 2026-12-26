// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"github.com/TaraTheStar/fintan/internal/bank"
)

// MaxForgetAsks is how many memories may wait to be forgotten in one
// conversation. Each is shown whole, and a list too long to read is one
// nobody reads before touching.
const MaxForgetAsks = 8

// AskForget files one memory of a conversation's persona for their person to
// have it forgotten, and answers with it. It removes nothing. The number is
// looked up in that persona's own memory and nowhere else, so "about me" and
// a sibling's memory cannot be named.
func (s *Store) AskForget(conversation string, record int64) (bank.Record, error) {
	persona, ended, err := s.ConversationPersona(conversation)
	if err != nil {
		return bank.Record{}, err
	}
	if ended {
		return bank.Record{}, ErrEnded
	}
	b, err := s.PersonaMemory(persona)
	if err != nil {
		return bank.Record{}, err
	}
	rec, found, err := b.Get(record)
	if err != nil {
		return bank.Record{}, err
	}
	if !found {
		return bank.Record{}, refuse("you have no memory #%d; `recall` shows the number of each", record)
	}
	waiting, err := s.ForgetAsks(conversation)
	if err != nil {
		return bank.Record{}, err
	}
	for _, w := range waiting {
		if w.ID == record {
			return rec, nil
		}
	}
	if len(waiting) >= MaxForgetAsks {
		return bank.Record{}, refuse("%d memories are already waiting for your person to answer, which is the limit", len(waiting))
	}
	_, err = s.db.Exec(`INSERT INTO forget_asks (conversation, record, asked_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
		conversation, record, s.stamp())
	return rec, err
}

// ForgetAsks is the memories waiting to be forgotten in a conversation,
// oldest ask first. One that is gone already, removed on the Memory page or
// from another conversation, is no longer waiting.
func (s *Store) ForgetAsks(conversation string) ([]bank.Record, error) {
	persona, _, err := s.ConversationPersona(conversation)
	if err != nil {
		return nil, err
	}
	b, err := s.PersonaMemory(persona)
	if err != nil {
		return nil, err
	}
	ids, err := s.forgetIDs(conversation)
	if err != nil {
		return nil, err
	}
	var out []bank.Record
	for _, id := range ids {
		rec, found, err := b.Get(id)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (s *Store) forgetIDs(conversation string) ([]int64, error) {
	rows, err := s.db.Query(`SELECT record FROM forget_asks WHERE conversation = ? ORDER BY asked_at, rowid`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// DeclineForget drops an ask. The memory stays.
func (s *Store) DeclineForget(conversation string, record int64) error {
	_, err := s.db.Exec(`DELETE FROM forget_asks WHERE conversation = ? AND record = ?`, conversation, record)
	return err
}
