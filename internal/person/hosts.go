// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

const (
	// MaxHostAsks is how many hosts may wait for an answer in one
	// conversation. A container can ask for a new one in a loop, and a
	// list too long to read is one nobody reads before touching.
	MaxHostAsks = 16
	// MaxHosts is how many hosts one conversation's container may be given.
	MaxHosts = 64
)

// ErrTooManyHosts is returned when a grant would take a conversation past
// MaxHosts.
var ErrTooManyHosts = fmt.Errorf("a conversation's container may reach %d hosts at most", MaxHosts)

// HostAsk is a host waiting for its person's answer.
type HostAsk struct {
	Host string
	// Tried says the container tried it and was refused. Otherwise the
	// persona asked for it.
	Tried bool
	// Known says this person has granted it before, in some conversation.
	Known bool
}

// NormalizeHost reads what a person or a persona wrote as a host and
// returns the host and port the broker compares: lower case, no final dot,
// port 443 when none is given. It refuses what is not one host: a URL, a
// path, a wildcard, a space.
func NormalizeHost(raw string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimSuffix(h, "/")
	if h == "" {
		return "", errors.New("no host was named")
	}
	// Only what a name, an address and a port are written in. Everything
	// else is refused and not cleaned up: a URL with a path, a wildcard, a
	// list, and anything that would read as something else in a sentence a
	// person approves.
	if strings.TrimLeft(h, "abcdefghijklmnopqrstuvwxyz0123456789-._:[]") != "" {
		return "", fmt.Errorf("%q is not a host: name one host, with a port if it is not 443, and no path or wildcard", raw)
	}
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		// No port, or an IPv6 address written bare.
		host, port = strings.Trim(h, "[]"), "443"
	}
	host = strings.TrimSuffix(host, ".")
	// Brackets are let through above only to hold an address; one left in
	// the host, or a colon in what is not an address, names nothing.
	if strings.ContainsAny(host, "[]") || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return "", fmt.Errorf("%q is not a host", raw)
	}
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("%q is not a host", raw)
	}
	n := 0
	for _, r := range port {
		if r < '0' || r > '9' || len(port) > 5 {
			return "", fmt.Errorf("%q has no numeric port", raw)
		}
		n = n*10 + int(r-'0')
	}
	if n < 1 || n > 65535 {
		return "", fmt.Errorf("%q has no port a host listens on", raw)
	}
	// The number, and not how it was written: "0443" is the port 443 is.
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// ShowHost writes a host for a person to read: without the port when it is
// the usual one for HTTPS.
func ShowHost(host string) string {
	if h, port, err := net.SplitHostPort(host); err == nil && port == "443" && !strings.Contains(h, ":") {
		return h
	}
	return host
}

// ConversationHosts is every host a conversation's container may reach.
func (s *Store) ConversationHosts(conversation string) ([]string, error) {
	return s.hostList(`SELECT host FROM conversation_hosts WHERE conversation = ? ORDER BY host`, conversation)
}

// KnownHosts is every host this person has granted before.
func (s *Store) KnownHosts() ([]string, error) {
	return s.hostList(`SELECT host FROM known_hosts ORDER BY host`)
}

func (s *Store) hostList(query string, args ...any) ([]string, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// AskHosts files hosts to wait for their person's answer, and grants
// nothing. A host already granted to the conversation, or already waiting,
// is left as it is. It answers with the hosts it filed, which is fewer than
// it was given once MaxHostAsks are waiting.
func (s *Store) AskHosts(conversation string, hosts []string, tried bool) ([]string, error) {
	if _, ended, err := s.ConversationPersona(conversation); err != nil {
		return nil, err
	} else if ended {
		return nil, ErrEnded
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var waiting int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM host_asks WHERE conversation = ?`, conversation).Scan(&waiting); err != nil {
		return nil, err
	}
	var filed []string
	for _, h := range hosts {
		var n int
		if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM conversation_hosts WHERE conversation = ?1 AND host = ?2)
			+ (SELECT COUNT(*) FROM host_asks WHERE conversation = ?1 AND host = ?2)`, conversation, h).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 || waiting >= MaxHostAsks {
			continue
		}
		t := 0
		if tried {
			t = 1
		}
		if _, err := tx.Exec(`INSERT INTO host_asks (conversation, host, tried, asked_at) VALUES (?, ?, ?, ?)`,
			conversation, h, t, s.stamp()); err != nil {
			return nil, err
		}
		waiting++
		filed = append(filed, h)
	}
	return filed, tx.Commit()
}

// HostAsks is what waits for an answer in a conversation, oldest first.
func (s *Store) HostAsks(conversation string) ([]HostAsk, error) {
	rows, err := s.db.Query(`SELECT a.host, a.tried, EXISTS (SELECT 1 FROM known_hosts k WHERE k.host = a.host)
		FROM host_asks a WHERE a.conversation = ? ORDER BY a.asked_at, a.rowid`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostAsk
	for rows.Next() {
		var a HostAsk
		if err := rows.Scan(&a.Host, &a.Tried, &a.Known); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GrantHosts lets a conversation's container reach hosts, remembers them
// for their person, and clears them from what was waiting. Only an approval
// of their person's reaches it. It answers with everything the conversation
// may now reach.
func (s *Store) GrantHosts(conversation string, hosts []string) ([]string, error) {
	if _, ended, err := s.ConversationPersona(conversation); err != nil {
		return nil, err
	} else if ended {
		return nil, ErrEnded
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := s.stamp()
	for _, h := range hosts {
		if _, err := tx.Exec(`INSERT INTO conversation_hosts (conversation, host, granted_at) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, conversation, h, now); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO known_hosts (host, approved_at) VALUES (?, ?)
			ON CONFLICT (host) DO UPDATE SET approved_at = excluded.approved_at`, h, now); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM host_asks WHERE conversation = ? AND host = ?`, conversation, h); err != nil {
			return nil, err
		}
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM conversation_hosts WHERE conversation = ?`, conversation).Scan(&n); err != nil {
		return nil, err
	}
	if n > MaxHosts {
		return nil, ErrTooManyHosts
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.ConversationHosts(conversation)
}

// DropHostAsks declines hosts that were waiting. Nothing was granted, so
// nothing is taken away.
func (s *Store) DropHostAsks(conversation string, hosts []string) error {
	for _, h := range hosts {
		if _, err := s.db.Exec(`DELETE FROM host_asks WHERE conversation = ? AND host = ?`, conversation, h); err != nil {
			return err
		}
	}
	return nil
}

// WithdrawHost takes a host back from a conversation's container, and
// answers with what it may still reach. The host stays remembered.
func (s *Store) WithdrawHost(conversation, host string) ([]string, error) {
	if _, err := s.db.Exec(`DELETE FROM conversation_hosts WHERE conversation = ? AND host = ?`, conversation, host); err != nil {
		return nil, err
	}
	return s.ConversationHosts(conversation)
}

// ForgetHost stops remembering a host. Conversations that were granted it
// keep it until they end.
func (s *Store) ForgetHost(host string) error {
	_, err := s.db.Exec(`DELETE FROM known_hosts WHERE host = ?`, host)
	return err
}
