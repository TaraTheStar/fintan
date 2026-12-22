// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/box"
)

func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.toml", `data_dir = "`+filepath.Join(dir, "data")+`"
[model]
endpoint = "http://127.0.0.1:8080/v1"
model = "local"
`)
	var out bytes.Buffer
	if err := checkConfig([]string{"-config", good}, &out); err != nil {
		t.Fatalf("a valid configuration was refused: %v", err)
	}
	if !strings.Contains(out.String(), "takes this configuration") {
		t.Errorf("said %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Error("checking a configuration made its data directory")
	}

	for name, tc := range map[string]struct{ body, want string }{
		"unknown setting": {`[model]
endpoint = "http://127.0.0.1:8080/v1"
model = "local"
images = true
newer_setting = 1
`, "unknown setting"},
		"invalid value": {`[model]
endpoint = "http://127.0.0.1:8080/v1"
model = "local"
compact_at = 50
`, "compact_at needs context_window"},
	} {
		t.Run(name, func(t *testing.T) {
			p := write(strings.ReplaceAll(name, " ", "-")+".toml", tc.body)
			out.Reset()
			err := checkConfig([]string{"-config", p}, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error saying %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("printed %q for a configuration it refused", out.String())
			}
		})
	}

	if err := checkConfig([]string{"-config", filepath.Join(dir, "missing.toml")}, &out); err == nil {
		t.Error("a missing file was accepted")
	}
}

// The link for the first person is printed to somebody watching, and not to
// output that is kept, such as a service's journal.
func TestTheSetupLinkIsNotWrittenToKeptOutput(t *testing.T) {
	st, err := box.Open(filepath.Join(t.TempDir(), "box.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	link := func(tok string) string { return "https://fintan.example.org/#/join/" + tok }
	var out, logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))

	if err := offerSetupLink(st, &out, false, link, log); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || strings.Contains(logs.String(), "/#/join/") {
		t.Fatalf("a link was written where it is kept: %q / %q", out.String(), logs.String())
	}
	if !strings.Contains(logs.String(), "fintan setup-link") {
		t.Errorf("the log does not say how to get a link: %q", logs.String())
	}

	if err := offerSetupLink(st, &out, true, link, log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "https://fintan.example.org/#/join/") {
		t.Fatalf("no link was printed to a terminal: %q", out.String())
	}

	tok, err := st.NewLink(box.LinkSetup, "", "", box.SetupLinkTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.Redeem(tok, box.Arrival{PersonName: "Ada", DeviceName: "laptop", Credential: []byte("c1"), PublicKey: []byte("k")}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := offerSetupLink(st, &out, true, link, log); err != nil || out.Len() != 0 {
		t.Fatalf("a box with people offered a link: %v %q", err, out.String())
	}
}
