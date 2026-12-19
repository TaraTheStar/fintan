// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/seal"
	"github.com/TaraTheStar/fintan/internal/timing"
)

const secretValue = "ghp_quagga-0123456789-secret-value"

func withKey(t *testing.T) (*Store, string, func()) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	key, pair := seal.NewKey(), seal.NewPair()
	s.Unlock(key, pair)
	return s, dir, func() { s.Unlock(key, pair) }
}

func codeTask(t *testing.T, s *Store, p string, secrets ...string) Task {
	t.Helper()
	planned, err := s.PlanTask(TaskDraft{Persona: p, Name: "Releases", Prompt: "Say what it found.", When: timing.Spec{Daily: "07:30"},
		Code: TaskCode{Kind: CodeScript, Script: "true\n", Secrets: secrets}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return planned
}

// A secret is sealed: its value is in no file the box writes, it opens
// while its person is there, and with them away its name is all there is.
func TestASecretIsSealedToItsPerson(t *testing.T) {
	s, dir, unlock := withKey(t)
	p := persona(t, s, "Wren").ID
	c, err := s.NewConversation(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSecret(SecretDraft{Name: "GH_TOKEN", Value: secretValue}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantSecrets(c.ID, []string{"GH_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	if held := filesHolding(t, dir, secretValue); len(held) != 0 {
		t.Errorf("the value is readable in %v", held)
	}
	got, err := s.OpenConversationSecret(c.ID, "GH_TOKEN")
	if err != nil || got.Name != "GH_TOKEN" || got.Value != secretValue {
		t.Fatalf("opened %q, %v", got.Name, err)
	}

	s.Lock()
	if _, err := s.OpenConversationSecret(c.ID, "GH_TOKEN"); !errors.Is(err, ErrLocked) {
		t.Errorf("with its person away the conversation's secrets answered %v", err)
	}
	if _, err := s.AddSecret(SecretDraft{Name: "OTHER", Value: "another-value"}); !errors.Is(err, ErrLocked) {
		t.Errorf("with its person away a secret was added: %v", err)
	}
	list, err := s.Secrets()
	if err != nil || len(list) != 1 || list[0].Name != "GH_TOKEN" || list[0].Kind != KindVariable {
		t.Errorf("the names with its person away: %+v, %v", list, err)
	}
	if names, _ := s.ConversationSecrets(c.ID); len(names) != 1 {
		t.Errorf("the conversation's names with its person away: %v", names)
	}

	// Taken back, and gone with the conversation.
	unlock()
	if err := s.WithdrawSecret(c.ID, "GH_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenConversationSecret(c.ID, "GH_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after it was taken back: %v", err)
	}
	s.GrantSecrets(c.ID, []string{"GH_TOKEN"})
	if err := s.DeleteConversation(c.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM conversation_secrets`).Scan(&n)
	if n != 0 {
		t.Errorf("%d grants outlived their conversation", n)
	}
}

func TestWhatASecretMayBeCalled(t *testing.T) {
	s, _, _ := withKey(t)
	for _, name := range []string{"", "1TOKEN", "MY TOKEN", "A;id", "A=1", "A$(id)", "Ä", "A-B", strings.Repeat("A", 65),
		"PATH", "path", "HOME", "IFS", "LD_PRELOAD", "ld_library_path", "https_proxy", "HTTPS_PROXY", "ENV", "BASH_ENV"} {
		if _, err := s.AddSecret(SecretDraft{Name: name, Value: "value-enough"}); err == nil {
			t.Errorf("a secret was named %q", name)
		}
	}
	for _, value := range []string{"", "a\x00b", strings.Repeat("x", MaxSecretValue+1)} {
		if _, err := s.AddSecret(SecretDraft{Name: "FINE", Value: value}); err == nil {
			t.Errorf("a value of %d bytes was kept", len(value))
		}
	}
	if _, err := s.AddSecret(SecretDraft{Name: "Token", Value: "value-enough"}); err != nil {
		t.Fatal(err)
	}
	// Two names that differ only by case would be one to a reader.
	if _, err := s.AddSecret(SecretDraft{Name: "TOKEN", Value: "value-enough"}); err == nil || !strings.Contains(err.Error(), "already a secret named Token") {
		t.Errorf("a second secret of the same name: %v", err)
	}
	// Whatever bytes a value has come back as they went in.
	awkward := "it's $(id) `id` \"q\"\nline two\ttab — ünï"
	if _, err := s.AddSecret(SecretDraft{Name: "AWKWARD", Value: awkward}); err != nil {
		t.Fatal(err)
	}
	got, err := s.openSecrets(s.db, []string{"AWKWARD"})
	if err != nil || got[0].Value != awkward {
		t.Errorf("an awkward value came back as %+v, %v", got, err)
	}
	for i := 0; ; i++ {
		_, err := s.AddSecret(SecretDraft{Name: "N_" + strings.Repeat("A", i+1), Value: "value-enough"})
		if err != nil {
			if list, _ := s.Secrets(); len(list) != MaxSecrets {
				t.Errorf("stopped at %d secrets: %v", len(list), err)
			}
			break
		}
		if i > MaxSecrets {
			t.Fatal("no limit on how many secrets")
		}
	}
}

// Approving a task that needs a secret leaves it a copy the box can read
// with nobody there. That copy is the one thing of a person's secrets that
// is readable on the box, it is the task's own, and it goes with the task.
func TestATaskKeepsACopyOfItsSecrets(t *testing.T) {
	s, dir, unlock := withKey(t)
	p := persona(t, s, "Wren").ID
	if _, err := s.AddSecret(SecretDraft{Name: "GH_TOKEN", Value: secretValue}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSecret(SecretDraft{Name: "UNUSED", Value: "never-given-to-any-task"}); err != nil {
		t.Fatal(err)
	}

	// Naming a secret this person does not have is refused when planned,
	// which is before any approval is shown.
	if _, err := s.PlanTask(TaskDraft{Persona: p, Name: "x", Prompt: "y", When: timing.Spec{Daily: "07:30"},
		Code: TaskCode{Kind: CodeScript, Script: "true\n", Secrets: []string{"NOPE"}}}, time.Now()); err == nil || !strings.Contains(err.Error(), `no secret named "NOPE"`) {
		t.Errorf("a task naming a secret that is not there: %v", err)
	}
	if _, err := s.PlanTask(TaskDraft{Persona: p, Name: "x", Prompt: "y", When: timing.Spec{Daily: "07:30"},
		Code: TaskCode{Secrets: []string{"GH_TOKEN"}}}, time.Now()); err == nil {
		t.Error("a task that runs no code was given a secret")
	}

	// With its person away the task cannot be made, and nothing of it is.
	planned := codeTask(t, s, p, "GH_TOKEN", "GH_TOKEN")
	s.Lock()
	if _, err := s.CreateTask(planned); !errors.Is(err, ErrLocked) {
		t.Fatalf("a task with a secret made with its person away: %v", err)
	}
	if n, _ := s.CountTasks(); n != 0 {
		t.Fatalf("%d tasks after one could not be made", n)
	}
	unlock()
	task, err := s.CreateTask(planned)
	if err != nil {
		t.Fatal(err)
	}

	// Now with nobody there.
	s.Lock()
	handed, missing, err := s.TaskSecrets(task.ID)
	if err != nil || len(missing) != 0 || len(handed) != 1 || handed[0].Name != "GH_TOKEN" || handed[0].Value != secretValue {
		t.Fatalf("the task's copy with nobody there: %d handed, missing %v, %v", len(handed), missing, err)
	}
	got, err := s.Task(task.ID)
	if err != nil || strings.Join(got.Code.Secrets, ",") != "GH_TOKEN" || len(got.Code.Missing) != 0 {
		t.Errorf("the task names %v, missing %v, %v", got.Code.Secrets, got.Code.Missing, err)
	}
	// The cost, said in the approval: this one value is readable on disk.
	// One never given to a task is not.
	if held := filesHolding(t, dir, secretValue); len(held) == 0 {
		t.Error("the task's copy is not where the box can read it")
	}
	if held := filesHolding(t, dir, "never-given-to-any-task"); len(held) != 0 {
		t.Errorf("a secret no task was given is readable in %v", held)
	}

	// A secret removed takes every copy with it. The task remembers that
	// it was to have one.
	if ok, err := s.RemoveSecret("GH_TOKEN"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if held := filesHolding(t, dir, secretValue); len(held) != 0 {
		t.Errorf("after the secret was removed its value is still in %v", held)
	}
	handed, missing, _ = s.TaskSecrets(task.ID)
	if len(handed) != 0 || strings.Join(missing, ",") != "GH_TOKEN" {
		t.Errorf("after the secret was removed: %d handed, missing %v", len(handed), missing)
	}
	if got, _ := s.Task(task.ID); strings.Join(got.Code.Missing, ",") != "GH_TOKEN" {
		t.Errorf("the task does not say what it lacks: %+v", got.Code)
	}

	// Put back under the same name, the task still lacks it until an
	// approval names it again; then the copy is the new value.
	unlock()
	if _, err := s.AddSecret(SecretDraft{Name: "GH_TOKEN", Value: "a-new-value-entirely"}); err != nil {
		t.Fatal(err)
	}
	if _, missing, _ := s.TaskSecrets(task.ID); len(missing) != 1 {
		t.Error("a secret added again reached a task with no approval")
	}
	if err := s.UpdateTask(task.ID, codeTask(t, s, p, "GH_TOKEN")); err != nil {
		t.Fatal(err)
	}
	if handed, missing, _ := s.TaskSecrets(task.ID); len(missing) != 0 || len(handed) != 1 || handed[0].Value != "a-new-value-entirely" {
		t.Errorf("after an approval named it again: %d handed, missing %v", len(handed), missing)
	}
	// An approval that names none takes the copy away.
	if err := s.UpdateTask(task.ID, codeTask(t, s, p)); err != nil {
		t.Fatal(err)
	}
	if held := filesHolding(t, dir, "a-new-value-entirely"); len(held) != 0 {
		t.Errorf("after the task was changed to hold none, the copy is still in %v", held)
	}
	// And it goes with the task.
	s.UpdateTask(task.ID, codeTask(t, s, p, "GH_TOKEN"))
	if ok, err := s.RemoveTask(task.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if held := filesHolding(t, dir, "a-new-value-entirely"); len(held) != 0 {
		t.Errorf("after the task was removed its copy is still in %v", held)
	}
}

// A secret kept before its person had a key is sealed when the key comes.
func TestASecretFromBeforeTheKeyIsSealedWhenItComes(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AddSecret(SecretDraft{Name: "GH_TOKEN", Value: secretValue}); err != nil {
		t.Fatal(err)
	}
	if remains, _ := s.ClearRemains(); !remains {
		t.Fatal("a secret in the clear is not counted as something to seal")
	}
	s.Unlock(seal.NewKey(), seal.NewPair())
	if _, err := s.SealInPlace(); err != nil {
		t.Fatal(err)
	}
	if held := filesHolding(t, dir, secretValue); len(held) != 0 {
		t.Errorf("after the key came the value is still readable in %v", held)
	}
	got, err := s.openSecrets(s.db, []string{"GH_TOKEN"})
	if err != nil || got[0].Value != secretValue {
		t.Errorf("sealed in place, it opens as %v, %v", got, err)
	}
}

// A login is for one host and says how it is sent. What cannot be sent is
// refused when it is kept, which is when its person is there to read why.
func TestALoginIsForOneHost(t *testing.T) {
	s, dir, _ := withKey(t)
	p := persona(t, s, "Wren").ID
	for name, d := range map[string]SecretDraft{
		"no host":               {Scheme: SchemeBearer},
		"a wildcard host":       {Host: "*.example.org", Scheme: SchemeBearer},
		"a host with a path":    {Host: "example.org/x", Scheme: SchemeBearer},
		"no way to send it":     {Host: "example.org"},
		"an unknown way":        {Host: "example.org", Scheme: "digest"},
		"a token for a user":    {Host: "example.org", Scheme: SchemeBearer, Who: "ada"},
		"a password and nobody": {Host: "example.org", Scheme: SchemeBasic},
		"a user with a colon":   {Host: "example.org", Scheme: SchemeBasic, Who: "a:b"},
		"no header":             {Host: "example.org", Scheme: SchemeHeader},
		"a header in two":       {Host: "example.org", Scheme: SchemeHeader, Who: "X Key"},
		"the Host header":       {Host: "example.org", Scheme: SchemeHeader, Who: "host"},
		"a framing header":      {Host: "example.org", Scheme: SchemeHeader, Who: "content-length"},
		"a proxy's header":      {Host: "example.org", Scheme: SchemeHeader, Who: "Proxy-Authorization"},
		"two lines":             {Host: "example.org", Scheme: SchemeBearer, Value: "a\r\nX-Injected: 1"},
	} {
		d.Name, d.Kind = "LOGIN", KindLogin
		if d.Value == "" {
			d.Value = "value-enough"
		}
		if _, err := s.AddSecret(d); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
	if _, err := s.AddSecret(SecretDraft{Name: "X", Kind: KindVariable, Host: "example.org", Value: "value-enough"}); err == nil {
		t.Error("a variable was kept for a host, which would say something untrue about it")
	}

	for _, c := range []struct {
		d            SecretDraft
		header, sent string
	}{
		{SecretDraft{Name: "GH", Host: "github.com", Scheme: SchemeBearer, Value: " tok-123456\n"}, "Authorization", "Bearer tok-123456"},
		{SecretDraft{Name: "GIT", Host: "git.example.org:8443", Scheme: SchemeBasic, Who: "ada", Value: "tok-123456"}, "Authorization", "Basic YWRhOnRvay0xMjM0NTY="},
		{SecretDraft{Name: "KEYED", Host: "api.example.org", Scheme: SchemeHeader, Who: "x-api-key", Value: "tok-123456"}, "X-Api-Key", "tok-123456"},
	} {
		c.d.Kind = KindLogin
		x, err := s.AddSecret(c.d)
		if err != nil {
			t.Fatalf("%s: %v", c.d.Name, err)
		}
		got, err := s.openSecrets(s.db, []string{x.Name})
		if err != nil {
			t.Fatal(err)
		}
		if h, v := got[0].Header(); h != c.header || v != c.sent {
			t.Errorf("%s is sent as %s: %s, want %s: %s", x.Name, h, v, c.header, c.sent)
		}
	}
	if held := filesHolding(t, dir, "tok-123456"); len(held) != 0 {
		t.Errorf("a login's value is readable in %v", held)
	}

	// Two logins for one host cannot both be used: nothing says which a
	// request would carry.
	if _, err := s.AddSecret(SecretDraft{Name: "GH_WORK", Kind: KindLogin, Host: "GitHub.com:443", Scheme: SchemeBearer, Value: "tok-other-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NamedSecrets([]string{"GH", "GH_WORK"}); err == nil || !strings.Contains(err.Error(), "both logins for github.com") {
		t.Errorf("two logins for one host in a task: %v", err)
	}
	c, err := s.NewConversation(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantSecrets(c.ID, []string{"GH", "KEYED"}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantSecrets(c.ID, []string{"GH_WORK"}); err == nil {
		t.Error("a second login for one host was given to a conversation that had one")
	}
	if got, _ := s.ConversationSecrets(c.ID); len(got) != 2 || got[0].Host != "github.com:443" || got[1].Who != "X-Api-Key" {
		t.Errorf("the conversation was given %+v", got)
	}

	// A task's copy says where it goes too, so a login changed afterwards
	// does not send the old value to a new host.
	task, err := s.CreateTask(codeTask(t, s, p, "GH"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RemoveSecret("KEYED"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	handed, _, err := s.TaskSecrets(task.ID)
	if err != nil || len(handed) != 1 || handed[0].Host != "github.com:443" || handed[0].Kind != KindLogin || handed[0].Value != "tok-123456" {
		t.Errorf("the task's copy of a login: %d, %v", len(handed), err)
	}
	if list, _ := s.TaskSecretList(task.ID); len(list) != 1 || list[0].Host != "github.com:443" {
		t.Errorf("the task lists %+v", list)
	}
}

// clientCertificate is a certificate and its key as a person would paste
// them.
func clientCertificate(t *testing.T, until time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ada"},
		NotBefore: until.Add(-48 * time.Hour), NotAfter: until}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) +
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
}

func TestAClientCertificateIsReadWhenItIsKept(t *testing.T) {
	s, _, _ := withKey(t)
	good := clientCertificate(t, time.Now().Add(24*time.Hour))
	other := clientCertificate(t, time.Now().Add(24*time.Hour))
	cut := strings.Index(good, "-----BEGIN PRIVATE KEY")
	otherCut := strings.Index(other, "-----BEGIN PRIVATE KEY")
	for name, value := range map[string]string{
		"not PEM":              "hello",
		"no key":               good[:cut],
		"no certificate":       good[cut:],
		"another's key":        good[:cut] + other[otherCut:],
		"one that has run out": clientCertificate(t, time.Now().Add(-time.Hour)),
	} {
		if _, err := s.AddSecret(SecretDraft{Name: "CERT", Kind: KindLogin, Host: "example.org", Scheme: SchemeCertificate, Value: value}); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
	// Either order, since people paste both.
	for name, value := range map[string]string{"CERT": good, "CERT_B": good[cut:] + good[:cut]} {
		if _, err := s.AddSecret(SecretDraft{Name: name, Kind: KindLogin, Host: "example.org", Scheme: SchemeCertificate, Value: value}); err != nil {
			t.Fatal(err)
		}
		got, err := s.openSecrets(s.db, []string{name})
		if err != nil {
			t.Fatal(err)
		}
		if c, err := got[0].Certificate(); err != nil || c.Leaf.Subject.CommonName != "ada" {
			t.Errorf("%s read back: %v", name, err)
		}
	}
}

const hostKeyLine = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

// The box makes an SSH key. Its person gives where it is for and which key
// the host must show, and gets the public half.
func TestTheBoxMakesAnSSHKey(t *testing.T) {
	s, dir, _ := withKey(t)
	p := persona(t, s, "Wren").ID
	for name, d := range map[string]SecretDraft{
		"a key somebody has":    {Host: "git.example", Who: "git", HostKey: hostKeyLine, Value: "-----BEGIN OPENSSH PRIVATE KEY-----"},
		"no user":               {Host: "git.example", HostKey: hostKeyLine},
		"a user on two lines":   {Host: "git.example", Who: "git\nProxyCommand x", HostKey: hostKeyLine},
		"a user that is a flag": {Host: "git.example", Who: "-oX", HostKey: hostKeyLine},
		"no host":               {Who: "git", HostKey: hostKeyLine},
		"a pattern for a host":  {Host: "*.example", Who: "git", HostKey: hostKeyLine},
		"no host key":           {Host: "git.example", Who: "git"},
		"two host keys":         {Host: "git.example", Who: "git", HostKey: hostKeyLine + "\n" + hostKeyLine},
	} {
		d.Name, d.Kind = "GIT", KindSSH
		if _, err := s.AddSecret(d); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
	x, err := s.AddSecret(SecretDraft{Name: "GIT", Kind: KindSSH, Host: "Git.Example", Who: "git", HostKey: hostKeyLine + " a comment"})
	if err != nil {
		t.Fatal(err)
	}
	if x.Host != "git.example:22" || x.Address() != "git@git.example" || x.HostKey != hostKeyLine || !strings.HasPrefix(x.Public, "ssh-ed25519 ") || !strings.HasSuffix(x.Public, " fintan-GIT") {
		t.Errorf("kept as %+v", x)
	}
	got, err := s.openSecrets(s.db, []string{"GIT"})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := got[0].Signer()
	if err != nil {
		t.Fatal(err)
	}
	public, _, err := x.SSHKeys()
	if err != nil || string(public.Marshal()) != string(signer.PublicKey().Marshal()) {
		t.Errorf("the public half is not the private one's: %v", err)
	}
	// Any line of it would do as well as the first: it is sealed whole.
	for _, line := range strings.Split(strings.TrimSpace(got[0].Value), "\n") {
		if held := filesHolding(t, dir, line); len(held) != 0 {
			t.Fatalf("the private half is readable in %v", held)
		}
	}

	// One for each host name, and a login over HTTPS beside it is another
	// matter.
	for _, d := range []SecretDraft{
		{Name: "GIT_B", Kind: KindSSH, Host: "git.example:2222", Who: "git", HostKey: hostKeyLine},
		{Name: "WEB", Kind: KindLogin, Host: "git.example", Scheme: SchemeBearer, Value: "value-enough"},
	} {
		if _, err := s.AddSecret(d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.NamedSecrets([]string{"GIT", "GIT_B"}); err == nil {
		t.Error("two keys for one host name were given together")
	}
	if _, err := s.NamedSecrets([]string{"GIT", "WEB"}); err != nil {
		t.Errorf("a key and a login for one host: %v", err)
	}

	task, err := s.CreateTask(codeTask(t, s, p, "GIT"))
	if err != nil {
		t.Fatal(err)
	}
	handed, _, err := s.TaskSecrets(task.ID)
	if err != nil || len(handed) != 1 || handed[0].Public != x.Public || handed[0].HostKey != hostKeyLine {
		t.Fatalf("the task's copy: %d, %v", len(handed), err)
	}
	if _, err := handed[0].Signer(); err != nil {
		t.Error(err)
	}
	if hosts := task.Code.Shown(); !slices.Contains(hosts, "git.example:22") {
		t.Errorf("the task is shown to reach %q", hosts)
	}
}

// A secret is sealed to what it is for. Whoever can write the disk and not
// read it cannot make a login for one host into a login for another, or into
// a variable handed to whatever runs: the row they changed opens nothing.
func TestASecretChangedOnDiskOpensNothing(t *testing.T) {
	for change, query := range map[string]string{
		"its host":   `UPDATE secrets SET host = 'evil.test:443'`,
		"its kind":   `UPDATE secrets SET kind = 'variable', host = '', scheme = ''`,
		"its scheme": `UPDATE secrets SET scheme = 'basic', who = 'x'`,
		"its name":   `UPDATE secrets SET name = 'OTHER'`,
	} {
		s, _, _ := withKey(t)
		kept, err := s.AddSecret(SecretDraft{Name: "API", Kind: KindLogin, Host: "api.example.org", Scheme: SchemeBearer, Value: secretValue})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.openSecrets(s.db, []string{kept.Name}); err != nil || got[0].Value != secretValue {
			t.Fatalf("as it was kept it opens as %v, %v", got, err)
		}
		if _, err := s.db.Exec(query); err != nil {
			t.Fatal(err)
		}
		name := kept.Name
		if change == "its name" {
			name = "OTHER"
		}
		if got, err := s.openSecrets(s.db, []string{name}); err == nil {
			t.Errorf("with %s changed on disk it still opens, as %+v", change, got[0].Secret)
		}
	}
}

// A secret sealed before secrets were bound to what they are for opens until
// its person next unlocks, is sealed again then, and from there opens only
// as the row it is.
func TestASecretSealedToItsRowAloneIsBoundAtTheNextUnlock(t *testing.T) {
	s, _, _ := withKey(t)
	kept, err := s.AddSecret(SecretDraft{Name: "API", Kind: KindLogin, Host: "api.example.org", Scheme: SchemeBearer, Value: secretValue})
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.sealer().seal(secretValue, rowBound(kept.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE secrets SET value = ?`, old); err != nil {
		t.Fatal(err)
	}
	if got, err := s.openSecrets(s.db, []string{"API"}); err != nil || got[0].Value != secretValue {
		t.Fatalf("before the unlock it opens as %v, %v", got, err)
	}
	if _, err := s.SealInPlace(); err != nil {
		t.Fatal(err)
	}
	s.Settle()
	if got, err := s.openSecrets(s.db, []string{"API"}); err != nil || got[0].Value != secretValue {
		t.Fatalf("bound again it opens as %v, %v", got, err)
	}
	// Put back the old way, it is refused: nothing is read that way now.
	if _, err := s.db.Exec(`UPDATE secrets SET value = ?`, old); err != nil {
		t.Fatal(err)
	}
	if got, err := s.openSecrets(s.db, []string{"API"}); err == nil {
		t.Errorf("settled, a value sealed to its row alone still opens: %v", got)
	}
}

// What the store refuses is marked as a refusal, which the page says in the
// store's words; anything else is a failure, which it does not.
func TestWhatTheStoreRefusesIsMarked(t *testing.T) {
	s, _, _ := withKey(t)
	p := persona(t, s, "Wren").ID
	if _, err := s.AddSecret(SecretDraft{Name: "GH_TOKEN", Value: secretValue}); err != nil {
		t.Fatal(err)
	}
	task, err := s.PlanTask(TaskDraft{Persona: p, Name: "x", Prompt: "y", When: timing.Spec{Daily: "07:30"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if task, err = s.CreateTask(task); err != nil {
		t.Fatal(err)
	}
	run, err := s.NewRun(task)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.NewConversation(p)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, MaxTaskSecrets+1)
	for i := range many {
		many[i] = "GH_TOKEN"
	}
	for name, err := range map[string]error{
		"a persona with no name":    func() error { _, err := s.CreatePersona(" ", ""); return err }(),
		"a character too long":      func() error { _, err := s.UpdatePersona(p, "Wren", strings.Repeat("x", MaxCharacterLen+1)); return err }(),
		"a secret with no value":    func() error { _, err := s.AddSecret(SecretDraft{Name: "EMPTY"}); return err }(),
		"a second secret by a name": func() error { _, err := s.AddSecret(SecretDraft{Name: "gh_token", Value: "x"}); return err }(),
		"too many secrets at once":  s.GrantSecrets(c.ID, many),
		"a model for a task's run":  s.SetConversationModel(run.ID, "other"),
	} {
		var r *Refusal
		if !errors.As(err, &r) {
			t.Errorf("%s: %v (%T) is not marked as a refusal", name, err, err)
		}
	}
}
