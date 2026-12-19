// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	azstore "github.com/TaraTheStar/azoth/store"
)

// What a store or the daemon refuses reaches the page in its own words.
// What fails in them reaches the log, and the page hears only that
// something went wrong: a database's error says how the box is built.
func TestRefusalsAreSaidAndFailuresAreLogged(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")

	ada.ok(ada.addSecret("TOKEN", tokenValue))
	if rp := ada.addSecret("token", tokenValue); rp.status != http.StatusBadRequest || !strings.Contains(rp.str("error"), "already a secret named TOKEN") {
		t.Errorf("a second secret by the same name: %d %s", rp.status, rp.raw)
	}

	made := ada.ok(ada.touch("task.create", daily(wren, "Look for releases.")))
	run := "/api/tasks/" + jsonInt(int64(made.m["id"].(float64))) + "/run"
	ada.ok(ada.post(run, map[string]string{}))
	if rp := ada.post(run, map[string]string{}); rp.status != http.StatusConflict || !strings.Contains(rp.str("error"), "a moment ago") {
		t.Errorf("a second run by hand at once: %d %s", rp.status, rp.raw)
	}

	// The store breaks under the page.
	db, err := azstore.Open(filepath.Join(ada.home().Store.Dir(), "person.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"secrets", "personas"} {
		if _, err := db.Exec(`ALTER TABLE ` + table + ` RENAME TO ` + table + `_gone`); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	for name, rp := range map[string]reply{
		"a secret":  ada.addSecret("OTHER", tokenValue),
		"a persona": ada.touch("persona.create", map[string]string{"name": "Kestrel", "character": "Brief."}),
	} {
		if rp.status != http.StatusInternalServerError || strings.Contains(string(rp.raw), "table") {
			t.Errorf("%s in a broken store: %d %s, want 500 saying nothing of it", name, rp.status, rp.raw)
		}
	}
	for _, table := range []string{"secrets", "personas"} {
		if !strings.Contains(r.logs.String(), "no such table: "+table) {
			t.Errorf("the failure to reach %s was not logged", table)
		}
	}
}
