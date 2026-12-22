// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"testing"

	azstore "github.com/TaraTheStar/azoth/store"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/seal"
)

// v1Pair is a key pair of X25519 alone, as a box made before version 2.
func v1Pair(t *testing.T) *seal.PrivateKey {
	t.Helper()
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := seal.ParsePrivate(x.Bytes())
	if err != nil || pair.Version() != 1 {
		t.Fatalf("an X25519 key read as v%d: %v", pair.Version(), err)
	}
	return pair
}

// keySealed is what a conversation's row holds of its own key.
func keySealed(t *testing.T, d *Daemon, id, conv string) []byte {
	t.Helper()
	dir, err := d.personDir(id)
	if err != nil {
		t.Fatal(err)
	}
	db, err := azstore.Open(dir + "/person.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var b []byte
	if err := db.QueryRow(`SELECT key_sealed FROM conversations WHERE id = ?`, conv).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func setKeySealed(t *testing.T, d *Daemon, id, conv string, b []byte) {
	t.Helper()
	dir, err := d.personDir(id)
	if err != nil {
		t.Fatal(err)
	}
	db, err := azstore.Open(dir + "/person.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE conversations SET key_sealed = ? WHERE id = ?`, b, conv); err != nil {
		t.Fatal(err)
	}
}

// aRun is a run of a task made with its person away, with one thing said
// in it.
func aRun(t *testing.T, h *Home, persona, said string) string {
	t.Helper()
	run, err := h.Store.NewRun(person.Task{ID: 1, Persona: persona, Name: "watch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Store.AppendMessage(run.ID, person.Message{Role: "assistant", Content: said}); err != nil {
		t.Fatal(err)
	}
	h.Store.ForgetWorkingKey(run.ID)
	return run.ID
}

// withV1Pair gives a person a settled key whose pair is X25519 alone, and
// restarts the box, as one upgraded from before version 2. It returns the
// daemon, the person's Home, their secret, data key and old pair.
func withV1Pair(t *testing.T, dir string) (*Daemon, *Home, string, []byte, []byte, *seal.PrivateKey) {
	t.Helper()
	d := open(t, dir, &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	secret := withKey(t, d, id, h)
	data := heldKey(h)
	h.Lock()
	offer(t, h, deviceOf(t, d, id), secret) // settles
	h.Lock()
	old := v1Pair(t)
	privSealed, err := seal.Seal(data, old.Bytes(), settledBound(id))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Box.SetPrivateSealed(id, privSealed); err != nil {
		t.Fatal(err)
	}
	if err := d.Box.SetPublicKey(id, old.PublicKey().Bytes()); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d = open(t, dir, &llmtest.Fake{})
	h, err = d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	return d, h, id, secret, data, old
}

// A box upgraded from before version 2 goes on sealing runs to a person's
// old pair until they unlock. That unlock gives them a pair with ML-KEM,
// seals every run's key again to it, and forgets the old private half.
func TestAnOldKeyPairIsRenewedAtUnlock(t *testing.T) {
	dir := t.TempDir()
	d, h, id, secret, data, old := withV1Pair(t, dir)
	wren, err := h.Store.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	run := aRun(t, h, wren.ID, "The curlew release is out.")
	if _, err := seal.OpenWith(old, keySealed(t, d, id, run), "run|"+run); err != nil {
		t.Fatalf("a run with its person away was not sealed to the pair they have: %v", err)
	}

	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	keys, err := d.Box.PersonKeys(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys.RetiredSealed) != 0 {
		t.Error("the old private half is still kept")
	}
	raw, err := seal.Open(data, keys.PrivateSealed, settledBound(id))
	if err != nil {
		t.Fatalf("the new private half is not sealed as settled: %v", err)
	}
	next, err := seal.ParsePrivate(raw)
	if err != nil || next.Version() != 2 {
		t.Fatalf("the new pair is v%d: %v", next.Version(), err)
	}
	if pub, err := seal.ParsePublic(keys.PublicKey); err != nil || !pub.Equal(next.PublicKey()) {
		t.Fatalf("the public half is not the new pair's: %v", err)
	}
	sealed := keySealed(t, d, id, run)
	if _, err := seal.OpenWith(old, sealed, "run|"+run); err == nil {
		t.Error("the run's key still opens with the old pair")
	}
	if _, err := seal.OpenWith(next, sealed, "run|"+run); err != nil {
		t.Errorf("the run's key does not open with the new pair: %v", err)
	}

	// A run from here is sealed to the new pair, and everything reads back
	// after a restart.
	later := aRun(t, h, wren.ID, "The bittern release is out.")
	if b := keySealed(t, d, id, later); b[0] != 2 {
		t.Errorf("a run after renewing leads with %d", b[0])
	}
	d.Close()
	d = open(t, dir, &llmtest.Fake{})
	h, err = d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking after a restart: %q", lock)
	}
	for conv, want := range map[string]string{run: "The curlew release is out.", later: "The bittern release is out."} {
		msgs, err := h.Store.Messages(conv)
		if err != nil || len(msgs) != 1 || msgs[0].Content != want {
			t.Fatalf("a run reads back as %+v, %v", msgs, err)
		}
	}
	if again, _ := d.Box.PersonKeys(id); !bytes.Equal(again.PublicKey, keys.PublicKey) {
		t.Error("a pair with ML-KEM was renewed again")
	}
}

// The box stops after the new pair is written and before every run is
// sealed to it. The next unlock finishes, from the old private half kept
// beside the new one.
func TestRenewingAPairCutShortIsFinishedAtTheNextUnlock(t *testing.T) {
	dir := t.TempDir()
	d, h, id, secret, data, old := withV1Pair(t, dir)
	wren, err := h.Store.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	first := aRun(t, h, wren.ID, "The curlew release is out.")
	second := aRun(t, h, wren.ID, "The bittern release is out.")

	// What renewPairLocked writes, and one of the two runs sealed again.
	next := seal.NewPair()
	privSealed, _ := seal.Seal(data, next.Bytes(), settledBound(id))
	retiredSealed, _ := seal.Seal(data, old.Bytes(), retiredBound(id))
	if err := d.Box.RenewKeyPair(id, next.PublicKey().Bytes(), privSealed, retiredSealed); err != nil {
		t.Fatal(err)
	}
	key, err := seal.OpenWith(old, keySealed(t, d, id, first), "run|"+first)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := seal.SealTo(next.PublicKey(), key, "run|"+first)
	d.Close()
	setKeySealed(t, d, id, first, again)

	d = open(t, dir, &llmtest.Fake{})
	h, err = d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	for conv, want := range map[string]string{first: "The curlew release is out.", second: "The bittern release is out."} {
		if _, err := seal.OpenWith(next, keySealed(t, d, id, conv), "run|"+conv); err != nil {
			t.Errorf("a run's key does not open with the new pair: %v", err)
		}
		msgs, err := h.Store.Messages(conv)
		if err != nil || len(msgs) != 1 || msgs[0].Content != want {
			t.Fatalf("a run reads back as %+v, %v", msgs, err)
		}
	}
	keys, _ := d.Box.PersonKeys(id)
	if len(keys.RetiredSealed) != 0 {
		t.Error("the old private half is still kept after everything was sealed again")
	}
	if !bytes.Equal(keys.PublicKey, next.PublicKey().Bytes()) {
		t.Error("finishing made yet another pair")
	}
}
