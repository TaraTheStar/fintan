// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

// A secret is something a person's container needs so that it can sign in
// somewhere: a token, a password, a key. It is sealed to its person's
// devices and opens only while they are there. A task runs with nobody
// there, so approving a task that needs one leaves the task a copy the box
// can read, and that copy is the only thing of a person's secrets that
// rests readable on the box.
//
// A name is not a secret. It is shown, logged, and told to a persona. A
// value is none of those, and nothing here returns one except to whatever
// is about to hand it to a command.

// The kinds of secret, by how one reaches a container.
const (
	// KindVariable is handed to each command as an environment variable,
	// so whatever runs there can read it.
	KindVariable = "variable"
	// KindLogin is a login for one HTTPS host. The box adds it to what the
	// container sends that host, and the container never holds it.
	KindLogin = "login"
	// KindSSH is an SSH key for one user at one host. The box makes it and
	// signs with it, and the container never holds it.
	KindSSH = "ssh"
)

// How a login is sent.
const (
	// SchemeBearer is a token, in the Authorization header.
	SchemeBearer = "bearer"
	// SchemeBasic is a user and a password. A git host takes a token as
	// the password.
	SchemeBasic = "basic"
	// SchemeHeader is a header of its own, for a service that asks for
	// its key in one.
	SchemeHeader = "header"
	// SchemeCertificate is a client certificate and its key, presented as
	// the connection opens and not sent in any request.
	SchemeCertificate = "certificate"
)

// The bounds on secrets.
const (
	MaxSecrets     = 32
	MaxSecretValue = 16 << 10
	// MaxTaskSecrets is how many one task or conversation may be given,
	// so that an approval can be read.
	MaxTaskSecrets = 8
)

// Secret is a secret as it is listed: everything but its value.
type Secret struct {
	ID   int64
	Name string
	Kind string
	// Host, Scheme and Who are a login's: where it is sent, how, and the
	// user or the header it is sent under.
	Host, Scheme, Who string
	// Public is an SSH key's public half, and HostKey the key its host
	// proves itself with. Who is then the user it signs in as.
	Public, HostKey string
	CreatedAt       string
}

// SecretDraft is a secret as somebody would have it kept.
type SecretDraft struct {
	Name, Kind, Host, Scheme, Who, Value string
	// HostKey is what an SSH key is approved with.
	HostKey string
}

// SecretValue is a secret opened, on its way to a command or to a host.
type SecretValue struct {
	Secret
	Value string
}

// Header is the header a login is sent in, and what it is set to.
func (v SecretValue) Header() (name, value string) {
	switch v.Scheme {
	case SchemeBasic:
		return "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte(v.Who+":"+v.Value))
	case SchemeHeader:
		return v.Who, v.Value
	}
	return "Authorization", "Bearer " + v.Value
}

// Certificate is a client certificate's login, read from the PEM text it
// is kept as.
func (v SecretValue) Certificate() (*tls.Certificate, error) {
	return readCertificate(v.Value)
}

func readCertificate(text string) (*tls.Certificate, error) {
	// The same text is searched for both: each skips what is not its own.
	// The error is replaced, since one about a key may quote it.
	c, err := tls.X509KeyPair([]byte(text), []byte(text))
	if err != nil {
		return nil, errors.New("a client certificate is PEM text holding the certificate and its private key, which must match and have no passphrase")
	}
	if c.Leaf == nil {
		if c.Leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return nil, errors.New("the certificate cannot be read")
		}
	}
	return &c, nil
}

// framing are headers that say how a request is carried, or where to. A
// login in one of them would break the request or send it elsewhere.
var framing = []string{
	"Host", "Connection", "Content-Length", "Content-Type", "Transfer-Encoding", "Upgrade", "Te", "Trailer", "Expect", "Keep-Alive",
}

// Check reads a secret as it would be kept, or says why it cannot be. It
// opens nothing, so an approval is written from it.
func (d SecretDraft) Check() (SecretDraft, error) {
	d.Name, d.Who = strings.TrimSpace(d.Name), strings.TrimSpace(d.Who)
	if err := ValidSecretName(d.Name); err != nil {
		return d, err
	}
	if d.Kind == KindSSH {
		return d.checkSSH()
	}
	switch {
	case d.HostKey != "":
		return d, errors.New("only an SSH key is kept with its host's key")
	case d.Value == "":
		return d, errors.New("a secret needs a value")
	case len(d.Value) > MaxSecretValue:
		return d, fmt.Errorf("a secret is limited to %d bytes", MaxSecretValue)
	case strings.ContainsRune(d.Value, 0):
		return d, errors.New("a secret cannot hold a zero byte: no variable can carry one")
	}
	if d.Kind == "" {
		d.Kind = KindVariable
	}
	switch d.Kind {
	case KindVariable:
		if d.Host != "" || d.Scheme != "" || d.Who != "" {
			return d, errors.New("a variable is for no one host: make it a login if it signs in to one")
		}
		return d, nil
	case KindLogin:
	default:
		return d, fmt.Errorf("%q is not a kind of secret", d.Kind)
	}
	host, err := NormalizeHost(d.Host)
	if err != nil {
		return d, err
	}
	d.Host = host
	if d.Scheme == SchemeCertificate {
		if d.Who != "" {
			return d, errors.New("a certificate says itself who it is for")
		}
		c, err := readCertificate(d.Value)
		if err != nil {
			return d, err
		}
		if time.Now().After(c.Leaf.NotAfter) {
			return d, fmt.Errorf("this certificate stopped being good on %s", c.Leaf.NotAfter.Format("2 January 2006"))
		}
		return d, nil
	}
	// A value pasted with the line's end on it is the commonest mistake,
	// and no header carries a line break.
	d.Value = strings.TrimSpace(d.Value)
	if d.Value == "" || !httpguts.ValidHeaderFieldValue(d.Value) {
		return d, errors.New("a login is one line of text")
	}
	switch d.Scheme {
	case SchemeBearer:
		if d.Who != "" {
			return d, errors.New("a token is sent for no user")
		}
	case SchemeBasic:
		if d.Who == "" || strings.ContainsAny(d.Who, ":") || !httpguts.ValidHeaderFieldValue(d.Who) {
			return d, errors.New("a login with a password needs its user, without a colon")
		}
	case SchemeHeader:
		canonical := http.CanonicalHeaderKey(d.Who)
		if !httpguts.ValidHeaderFieldName(d.Who) || slices.Contains(framing, canonical) || strings.HasPrefix(canonical, "Proxy-") {
			return d, fmt.Errorf("%q is not a header a login can be sent in", d.Who)
		}
		d.Who = canonical
	default:
		return d, errors.New("say how the login is sent: as a token, as a user's password, in a header, or as a certificate")
	}
	return d, nil
}

// reservedNames are variables a command's own working depends on. A secret
// under one of them would change what runs, or where its traffic goes.
var reservedNames = []string{
	"PATH", "HOME", "IFS", "ENV", "BASH_ENV", "SHELL", "USER", "LOGNAME", "PWD", "OLDPWD", "TERM", "HOSTNAME",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "PS1", "PS2", "PS4", "CDPATH",
}

// ValidSecretName says whether a secret may be called name, and why not.
// The name is the variable it is handed over under, so it is a bare shell
// identifier. The container runner checks that half again where it writes
// the name into shell source.
func ValidSecretName(name string) error {
	if name == "" {
		return errors.New("a secret needs a name")
	}
	if len(name) > 64 {
		return errors.New("a secret's name is limited to 64 characters")
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return fmt.Errorf("%q cannot name a secret: letters, digits and _ only, not starting with a digit, since it is the variable a command reads it from", name)
		}
	}
	upper := strings.ToUpper(name)
	if slices.Contains(reservedNames, upper) || strings.HasPrefix(upper, "LD_") {
		return fmt.Errorf("%s is a variable commands depend on, and cannot name a secret", name)
	}
	return nil
}

// secretBound is what a secret's value is sealed to: its row, and everything
// about it that decides where the value goes. A login is sent to its host and
// a variable is handed to whatever runs, and both are read from the row in
// the clear. Sealed to the row alone, a value would still open after whoever
// can write the disk had made a login for one host into a login for another,
// or into a variable, and the box would deliver it there. Sealed to these
// too, a row that was changed opens nothing.
func secretBound(x Secret) string {
	h := sha256.New()
	for _, part := range []string{x.Name, x.Kind, x.Host, x.Scheme, x.Who, x.Public, x.HostKey} {
		// Each part with its length, so no two rows read as the same run of
		// bytes by moving a character from one part to the next.
		_, _ = fmt.Fprintf(h, "%d:%s|", len(part), part)
	}
	return "s|" + strconv.FormatInt(x.ID, 10) + "|value|" + hex.EncodeToString(h.Sum(nil))
}

// rowBound is what a secret was sealed to before it was bound to what it is
// for. It is read only until the Store is settled.
func rowBound(id int64) string { return "s|" + strconv.FormatInt(id, 10) + "|value" }

// secretRow is a secret with its value as stored.
type secretRow struct {
	Secret
	value stored
}

// secretRows reads secrets with their values as stored, for the callers that
// open or seal them.
func (s *Store) secretRows(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, where string, args ...any) ([]secretRow, error) {
	rows, err := q.Query(`SELECT id, name, kind, host, scheme, who, public, host_key, created_at, value FROM secrets `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secretRow
	for rows.Next() {
		var x secretRow
		if err := rows.Scan(&x.ID, &x.Name, &x.Kind, &x.Host, &x.Scheme, &x.Who, &x.Public, &x.HostKey, &x.CreatedAt, &x.value); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// openSecret opens one secret's value. Until the Store is settled, a value
// sealed to its row alone still opens, since that is how every secret was
// sealed before; rebindSecrets seals each again at the next unlock.
func (k sealer) openSecret(x secretRow) (string, error) {
	value, err := k.open(x.value, secretBound(x.Secret))
	if err != nil && !k.strict && len(x.value.sealed) != 0 && k.key != nil {
		if old, oldErr := k.open(x.value, rowBound(x.ID)); oldErr == nil {
			return old, nil
		}
	}
	return value, err
}

// rebindSecrets seals again each secret that is sealed to its row alone.
// One that opens neither way is left as it is, to be refused when it is
// used.
func (s *Store) rebindSecrets(k sealer) error {
	all, err := s.secretRows(s.db, ``)
	if err != nil {
		return err
	}
	for _, x := range all {
		if len(x.value.sealed) == 0 {
			continue
		}
		if _, err := k.open(x.value, secretBound(x.Secret)); err == nil {
			continue
		}
		value, err := k.open(x.value, rowBound(x.ID))
		if err != nil {
			continue
		}
		sealed, err := k.seal(value, secretBound(x.Secret))
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE secrets SET value = ? WHERE id = ?`, sealed, x.ID); err != nil {
			return err
		}
	}
	return nil
}

// AddSecret keeps a new secret. It needs its person's key, which is there
// when they are.
func (s *Store) AddSecret(d SecretDraft) (Secret, error) {
	d, err := d.Check()
	if err != nil {
		return Secret{}, refused(err)
	}
	name := d.Name
	k := s.sealer()
	if !k.clear && k.key == nil {
		return Secret{}, ErrLocked
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM secrets`).Scan(&n); err != nil {
		return Secret{}, err
	}
	if n >= MaxSecrets {
		return Secret{}, refuse("there are already %d secrets, which is the limit", n)
	}
	// Names differ by more than case, or two would be one to a reader.
	var taken string
	err = s.db.QueryRow(`SELECT name FROM secrets WHERE name = ? COLLATE NOCASE`, name).Scan(&taken)
	if err == nil {
		return Secret{}, refuse("there is already a secret named %s; remove it first", taken)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Secret{}, err
	}
	out := Secret{Name: name, Kind: d.Kind, Host: d.Host, Scheme: d.Scheme, Who: d.Who, HostKey: d.HostKey, CreatedAt: s.stamp()}
	if out.Kind == KindSSH {
		if d.Value, out.Public, err = makeSSHKey(name); err != nil {
			return Secret{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Secret{}, err
	}
	defer tx.Rollback()
	// The row first: the value is bound to its id. The placeholder is a
	// sealed-looking empty blob and never a value.
	res, err := tx.Exec(`INSERT INTO secrets (name, kind, host, scheme, who, public, host_key, value, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, x'', ?)`,
		out.Name, out.Kind, out.Host, out.Scheme, out.Who, out.Public, out.HostKey, out.CreatedAt)
	if err != nil {
		return Secret{}, err
	}
	if out.ID, err = res.LastInsertId(); err != nil {
		return Secret{}, err
	}
	sealed, err := k.seal(d.Value, secretBound(out))
	if err != nil {
		return Secret{}, err
	}
	if _, err := tx.Exec(`UPDATE secrets SET value = ? WHERE id = ?`, sealed, out.ID); err != nil {
		return Secret{}, err
	}
	return out, tx.Commit()
}

// Secrets lists a person's secrets by name. It needs no key.
func (s *Store) Secrets() ([]Secret, error) {
	return s.secretList(`SELECT id, name, kind, host, scheme, who, public, host_key, created_at FROM secrets ORDER BY name COLLATE NOCASE`)
}

func (s *Store) secretList(query string, args ...any) ([]Secret, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Secret
	for rows.Next() {
		var x Secret
		if err := rows.Scan(&x.ID, &x.Name, &x.Kind, &x.Host, &x.Scheme, &x.Who, &x.Public, &x.HostKey, &x.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// RemoveSecret deletes a secret, every conversation's grant of it, and
// every copy a task was left. A task that was handed it keeps the fact
// that it was, and runs nothing until its person changes it.
func (s *Store) RemoveSecret(name string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRow(`SELECT id FROM secrets WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, q := range []string{
		`DELETE FROM conversation_secrets WHERE secret = ?`,
		`DELETE FROM secrets WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE task_secrets SET value = NULL WHERE name = ?`, name); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.scrub()
	return true, nil
}

// NamedSecrets reads a list of secrets something is to be given and answers
// with each as it is kept, sorted, each once. Two logins for one host are
// refused: a request to it can carry only one.
func (s *Store) NamedSecrets(names []string) ([]Secret, error) {
	if len(names) > MaxTaskSecrets {
		return nil, refuse("at most %d secrets may be given at once", MaxTaskSecrets)
	}
	have, err := s.Secrets()
	if err != nil {
		return nil, err
	}
	var out []Secret
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		i := slices.IndexFunc(have, func(x Secret) bool { return x.Name == name })
		if i < 0 {
			return nil, refuse("you have no secret named %q", name)
		}
		if !slices.ContainsFunc(out, func(x Secret) bool { return x.Name == name }) {
			out = append(out, have[i])
		}
	}
	slices.SortFunc(out, func(a, b Secret) int { return strings.Compare(a.Name, b.Name) })
	return out, oneLoginEach(out)
}

// Described fills in what each secret a proposed task names is, as far as
// its person still has them.
func (s *Store) Described(c TaskCode) TaskCode {
	if len(c.Secrets) > 0 {
		c.Given, _ = s.NamedSecrets(c.Secrets)
	}
	return c
}

func oneLoginEach(list []Secret) error {
	by := map[string]string{}
	for _, x := range list {
		at, shown := "", ""
		switch x.Kind {
		case KindLogin:
			at, shown = x.Host, ShowHost(x.Host)
		case KindSSH:
			// By name alone: ssh finds a host's settings by its name, and
			// two keys under one name would be one setting.
			host, _, _ := net.SplitHostPort(x.Host)
			at, shown = "ssh "+host, host
		default:
			continue
		}
		if other := by[at]; other != "" {
			return refuse("%s and %s are both logins for %s, and only one can be used there", other, x.Name, shown)
		}
		by[at] = x.Name
	}
	return nil
}

func secretNames(list []Secret) []string {
	var out []string
	for _, x := range list {
		out = append(out, x.Name)
	}
	return out
}

// openSecrets opens the named secrets with their person's key.
func (s *Store) openSecrets(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, names []string) ([]SecretValue, error) {
	k := s.sealer()
	var out []SecretValue
	for _, name := range names {
		found, err := s.secretRows(q, `WHERE name = ?`, name)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("you have no secret named %q", name)
		}
		value, err := k.openSecret(found[0])
		if err != nil {
			return nil, err
		}
		out = append(out, SecretValue{Secret: found[0].Secret, Value: value})
	}
	return out, nil
}

// ---- a conversation's ----

// GrantSecrets gives a conversation's container the named secrets: a
// variable to be handed, a login to be used for it.
func (s *Store) GrantSecrets(conversation string, names []string) error {
	fresh, err := s.NamedSecrets(names)
	if err != nil {
		return err
	}
	all, err := s.ConversationSecrets(conversation)
	if err != nil {
		return err
	}
	for _, x := range fresh {
		if !slices.ContainsFunc(all, func(y Secret) bool { return y.Name == x.Name }) {
			all = append(all, x)
		}
	}
	if len(all) > MaxTaskSecrets {
		return refuse("a conversation may be given %d secrets at most", MaxTaskSecrets)
	}
	if err := oneLoginEach(all); err != nil {
		return err
	}
	for _, x := range fresh {
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO conversation_secrets (conversation, secret) VALUES (?, ?)`, conversation, x.ID); err != nil {
			return err
		}
	}
	return nil
}

// WithdrawSecret takes a secret back from a conversation.
func (s *Store) WithdrawSecret(conversation, name string) error {
	_, err := s.db.Exec(`DELETE FROM conversation_secrets WHERE conversation = ?
		AND secret = (SELECT id FROM secrets WHERE name = ?)`, conversation, name)
	return err
}

// ConversationSecrets is what a conversation's container was given. It
// needs no key.
func (s *Store) ConversationSecrets(conversation string) ([]Secret, error) {
	return s.secretList(`SELECT x.id, x.name, x.kind, x.host, x.scheme, x.who, x.public, x.host_key, x.created_at
		FROM conversation_secrets c JOIN secrets x ON x.id = c.secret WHERE c.conversation = ? ORDER BY x.name`, conversation)
}

// OpenConversationSecret opens one secret a conversation's container was
// given. One taken back since is not found, and with its person away it
// answers ErrLocked.
func (s *Store) OpenConversationSecret(conversation, name string) (SecretValue, error) {
	all, err := s.ConversationSecrets(conversation)
	if err != nil {
		return SecretValue{}, err
	}
	if !slices.ContainsFunc(all, func(x Secret) bool { return x.Name == name }) {
		return SecretValue{}, ErrNotFound
	}
	got, err := s.openSecrets(s.db, []string{name})
	if err != nil {
		return SecretValue{}, err
	}
	return got[0], nil
}

// ---- a task's ----

// TaskSecrets is what a task is handed, read from the copies its approval
// left. missing names each one whose secret has been removed since: a task
// with any runs nothing.
func (s *Store) TaskSecrets(task int64) (handed []SecretValue, missing []string, err error) {
	rows, err := s.db.Query(`SELECT name, kind, host, scheme, who, public, host_key, value FROM task_secrets WHERE task = ? ORDER BY name`, task)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Secret
		var value sql.NullString
		if err := rows.Scan(&x.Name, &x.Kind, &x.Host, &x.Scheme, &x.Who, &x.Public, &x.HostKey, &value); err != nil {
			return nil, nil, err
		}
		if !value.Valid {
			missing = append(missing, x.Name)
			continue
		}
		handed = append(handed, SecretValue{Secret: x, Value: value.String})
	}
	return handed, missing, rows.Err()
}

// TaskSecretList is what a task was given by its approval, values left
// out.
func (s *Store) TaskSecretList(task int64) ([]Secret, error) {
	return s.secretList(`SELECT 0, name, kind, host, scheme, who, public, host_key, '' FROM task_secrets WHERE task = ? ORDER BY name`, task)
}

// copyTaskSecrets replaces a task's copies with fresh ones of the named
// secrets. It is called by the approval that named them, which is when
// their person is there to open them.
//
// replaced says copies were there before. Their rows are gone and the
// pages they were on are not: the caller scrubs once it has committed.
func (s *Store) copyTaskSecrets(tx *sql.Tx, task int64, names []string) (replaced bool, err error) {
	res, err := tx.Exec(`DELETE FROM task_secrets WHERE task = ?`, task)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	replaced = n > 0
	if len(names) == 0 {
		return replaced, nil
	}
	values, err := s.openSecrets(tx, names)
	if err != nil {
		return false, err
	}
	for _, v := range values {
		if _, err := tx.Exec(`INSERT INTO task_secrets (task, name, kind, host, scheme, who, public, host_key, value) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			task, v.Name, v.Kind, v.Host, v.Scheme, v.Who, v.Public, v.HostKey, v.Value); err != nil {
			return false, err
		}
	}
	return replaced, nil
}

// scrub writes the database out afresh and folds its log in, so that a
// value whose row was deleted or rewritten is not left on the pages it was
// on. Neither failing undoes what was done.
func (s *Store) scrub() {
	_, _ = s.db.Exec(`VACUUM`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
}
