// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const good = `
data_dir = "/var/lib/fintan"

[server]
listen = ":8443"
origin = "https://fintan.example.org"
cert = "/etc/fintan/cert.pem"
key = "/etc/fintan/key.pem"

[model]
endpoint = "http://localhost:8080/v1"
model = "default"
`

func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fintan.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoad(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := c.RPID(); id != "fintan.example.org" {
		t.Errorf("RPID = %q", id)
	}
	if c.CanonicalOrigin() != "https://fintan.example.org" {
		t.Errorf("origin = %q", c.CanonicalOrigin())
	}
}

func TestRPIDDropsThePort(t *testing.T) {
	c, err := load(t, strings.Replace(good, "https://fintan.example.org", "https://localhost:8443/", 1))
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := c.RPID(); id != "localhost" {
		t.Errorf("RPID = %q", id)
	}
	if c.CanonicalOrigin() != "https://localhost:8443" {
		t.Errorf("origin = %q", c.CanonicalOrigin())
	}
}

func TestRefusals(t *testing.T) {
	for name, mutate := range map[string]func(string) string{
		"plain http origin": func(s string) string { return strings.Replace(s, "https://fintan", "http://fintan", 1) },
		"origin with a path": func(s string) string {
			return strings.Replace(s, "fintan.example.org\"", "fintan.example.org/app\"", 1)
		},
		// A browser sends one spelling of an origin, and it is compared exactly.
		"origin in capitals": func(s string) string {
			return strings.Replace(s, "https://fintan.example.org", "https://Fintan.Example.org", 1)
		},
		"origin naming port 443": func(s string) string {
			return strings.Replace(s, "fintan.example.org\"", "fintan.example.org:443\"", 1)
		},
		"origin with a final dot":         func(s string) string { return strings.Replace(s, "fintan.example.org\"", "fintan.example.org.\"", 1) },
		"no certificate":                  func(s string) string { return strings.Replace(s, `cert = "/etc/fintan/cert.pem"`, "", 1) },
		"no model":                        func(s string) string { return strings.Replace(s, `model = "default"`, "", 1) },
		"misspelt key":                    func(s string) string { return strings.Replace(s, "listen =", "lisen =", 1) },
		"bad listen":                      func(s string) string { return strings.Replace(s, `":8443"`, `"8443"`, 1) },
		"bad search":                      func(s string) string { return s + "\n[search]\nsearxng = \"searx.example.org\"\n" },
		"negative window":                 func(s string) string { return s + "context_window = -1\n" },
		"condensing level with no window": func(s string) string { return s + "compact_at = 40\n" },
		"condensing level over the top":   func(s string) string { return s + "context_window = 32000\ncompact_at = 100\n" },
	} {
		if _, err := load(t, mutate(good)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAPIKeyComesFromItsFile(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	os.WriteFile(keyFile, []byte("  sk-test\n"), 0o600)
	c, err := load(t, good+"api_key_file = \""+keyFile+"\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if k, err := c.APIKey(); err != nil || k != "sk-test" {
		t.Errorf("APIKey = %q, %v", k, err)
	}
	c.Model.APIKeyFile = filepath.Join(dir, "missing")
	if _, err := c.APIKey(); err == nil {
		t.Error("a named key file that is missing was treated as no key")
	}
}

// The example file in the repository is a configuration the box accepts.
func TestTheExampleFileLoads(t *testing.T) {
	c, err := Load(filepath.Join("..", "..", "fintan.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Model.ContextWindow == 0 || c.Search.SearXNG != "" {
		t.Errorf("example = %+v", c)
	}
}

// With no [server] section the box serves this machine only, over plain
// HTTP at the one name a browser allows passkeys on without a certificate.
func TestABoxWithNoServerSectionIsForThisMachine(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "fintan.toml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	model := "[model]\nendpoint = \"http://localhost:8080/v1\"\nmodel = \"m\"\n"
	c, err := Load(write(model))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Local() || c.Server.Listen != "127.0.0.1:"+LocalPort || c.CanonicalOrigin() != "http://localhost:"+LocalPort {
		t.Errorf("defaults = %+v", c.Server)
	}
	if id, err := c.RPID(); err != nil || id != "localhost" {
		t.Errorf("RPID = %q, %v", id, err)
	}
	for name, server := range map[string]string{
		"plain http on every address": "listen = \":8377\"\norigin = \"http://localhost:8377\"",
		"plain http on a lan address": "listen = \"192.168.1.5:8377\"\norigin = \"http://localhost:8377\"",
		"plain http on a name":        "listen = \"localhost:8377\"\norigin = \"http://localhost:8377\"",
		"plain http for another name": "listen = \"127.0.0.1:8377\"\norigin = \"http://box.example.org:8377\"",
		"plain http for 127.0.0.1":    "listen = \"127.0.0.1:8377\"\norigin = \"http://127.0.0.1:8377\"",
		"plain http with a cert":      "listen = \"127.0.0.1:8377\"\norigin = \"http://localhost:8377\"\ncert = \"c\"\nkey = \"k\"",
		"https with no cert":          "listen = \"127.0.0.1:8377\"\norigin = \"https://localhost:8377\"",
		"only a listen address":       "listen = \"127.0.0.1:8377\"",
	} {
		if _, err := Load(write("[server]\n" + server + "\n" + model)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	for name, server := range map[string]string{
		"another port": "listen = \"127.0.0.1:9000\"\norigin = \"http://localhost:9000\"",
		"ipv6":         "listen = \"[::1]:9000\"\norigin = \"http://localhost:9000\"",
	} {
		if c, err := Load(write("[server]\n" + server + "\n" + model)); err != nil || !c.Local() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMoreModelsAreListed(t *testing.T) {
	c, err := load(t, good+"label = \"Qwen\"\ncontext_window = 131072\ncompact_at = 40\n\n[[models]]\nmodel = \"other\"\ncontext_window = 32000\ncompact_at = 80\n\n[[models]]\nmodel = \"kept\"\nlabel = \"Kept back\"\nrestricted = true\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Model.Label != "Qwen" || len(c.Models) != 2 || c.Models[0].ContextWindow != 32000 || !c.Models[1].Restricted || c.Models[1].Label != "Kept back" {
		t.Errorf("models = %+v, default label %q", c.Models, c.Model.Label)
	}
	// Each model's level is its own, and one that states none has none.
	if c.Model.CompactAt != 40 || c.Models[0].CompactAt != 80 || c.Models[1].CompactAt != 0 {
		t.Errorf("levels = %d, %d, %d", c.Model.CompactAt, c.Models[0].CompactAt, c.Models[1].CompactAt)
	}
	for name, tc := range map[string]struct{ add, want string }{
		"no name":            {"[[models]]\ncontext_window = 1\n", "each need model"},
		"listed twice":       {"[[models]]\nmodel = \"a\"\n[[models]]\nmodel = \"a\"\n", "listed twice"},
		"the default again":  {"[[models]]\nmodel = \"default\"\n", "listed twice"},
		"a negative window":  {"[[models]]\nmodel = \"a\"\ncontext_window = -1\n", "negative"},
		"condensing blindly": {"[[models]]\nmodel = \"a\"\ncompact_at = 50\n", "compact_at needs context_window"},
		"a level past all":   {"[[models]]\nmodel = \"a\"\ncontext_window = 1000\ncompact_at = 96\n", "from 10 to 95"},
		// The default answers every new conversation and every task, so
		// there is no way to say it is kept from anybody.
		"a restricted default": {"restricted = true\n", "unknown setting"},
	} {
		if _, err := load(t, good+tc.add); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, tc.want)
		}
	}
}

// Whether a model can see is written for each, and one that says nothing is
// sent no pictures.
func TestWhichModelsCanSee(t *testing.T) {
	c, err := load(t, good+"images = true\n\n[[models]]\nmodel = \"blind\"\n\n[[models]]\nmodel = \"sees\"\nimages = true\n")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Model.Images || c.Models[0].Images || !c.Models[1].Images {
		t.Errorf("images = %v, %v, %v", c.Model.Images, c.Models[0].Images, c.Models[1].Images)
	}
	if c, err = load(t, good); err != nil || c.Model.Images {
		t.Errorf("a model nothing was said of can see: %v, %v", c, err)
	}
}

func TestContainersAreOffUnlessAnImageIsNamed(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Containers.Enabled() {
		t.Fatal("a box with no [containers] section runs containers")
	}

	c, err = load(t, good+"\n[containers]\nimage = \"docker.io/library/alpine:3\"\n")
	if err != nil {
		t.Fatal(err)
	}
	k := c.Containers
	if !k.Enabled() || k.MemoryBytes() != 1<<30 || k.DiskBytes() != 2<<30 || k.KeptBytes() != 2<<30 || k.Processes != 256 || k.CPUs != 2 ||
		k.Timeout() != 10*time.Minute || k.IdleFor() != 10*time.Minute || k.AtOnce != 4 {
		t.Errorf("defaults = %+v", k)
	}

	c, err = load(t, good+"\n[containers]\nimage = \"x\"\nmemory = \"512m\"\ndisk = \"4G\"\nkept = \"100m\"\nprocesses = 64\ncpus = 0.5\ncommand_timeout = \"90s\"\nidle = \"1h\"\nat_once = 9\n")
	if err != nil {
		t.Fatal(err)
	}
	k = c.Containers
	if k.MemoryBytes() != 512<<20 || k.DiskBytes() != 4<<30 || k.KeptBytes() != 100<<20 || k.Processes != 64 || k.CPUs != 0.5 ||
		k.Timeout() != 90*time.Second || k.IdleFor() != time.Hour || k.AtOnce != 9 {
		t.Errorf("settings = %+v", k)
	}

	for name, section := range map[string]string{
		"limits with no image":             "memory = \"1g\"\n",
		"memory not a size":                "image = \"x\"\nmemory = \"lots\"\n",
		"memory too small":                 "image = \"x\"\nmemory = \"4m\"\n",
		"negative disk":                    "image = \"x\"\ndisk = \"-1g\"\n",
		"kept not a size":                  "image = \"x\"\nkept = \"some\"\n",
		"too few processes":                "image = \"x\"\nprocesses = 2\n",
		"timeout not a time":               "image = \"x\"\ncommand_timeout = \"soon\"\n",
		"no idle at all":                   "image = \"x\"\nidle = \"0s\"\n",
		"a socket and nobody to ask on it": "image = \"x\"\nsocket = \"/run/fintan/ask\"\n",
		"fewer than none at once":          "image = \"x\"\nat_once = -1\n",
		"somebody to ask and no socket":    "image = \"x\"\nasked_by = \"fintan\"\n",
		"a socket somewhere or other":      "image = \"x\"\nsocket = \"ask\"\nasked_by = \"fintan\"\n",
		"a misspelt limit":                 "image = \"x\"\nmemmory = \"1g\"\n",
	} {
		if _, err := load(t, good+"\n[containers]\n"+section); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The two processes read one file and know the box by its data directory.
// Left out, that would be a different one for each account.
func TestAnotherProcessForContainersNeedsTheDataDirectoryWritten(t *testing.T) {
	const section = "\n[containers]\nimage = \"x\"\nsocket = \"/run/fintan-containers/ask\"\nasked_by = \"fintan\"\n"
	c, err := load(t, "data_dir = \"/var/lib/fintan/data\"\n[model]\nendpoint = \"http://127.0.0.1:1/v1\"\nmodel = \"m\"\n"+section)
	if err != nil || c.Containers.Socket != "/run/fintan-containers/ask" || c.Containers.AskedBy != "fintan" {
		t.Fatalf("%v", err)
	}
	if _, err := load(t, "[model]\nendpoint = \"http://127.0.0.1:1/v1\"\nmodel = \"m\"\n"+section); err == nil {
		t.Error("accepted with no data_dir")
	}
}

// How long the box waits for the model server to answer at all: ten minutes
// unless the file says otherwise, and never something that is not a time.
func TestFirstReply(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Model.FirstReplyWait() != DefaultFirstReply || DefaultFirstReply != 10*time.Minute {
		t.Errorf("default = %s", c.Model.FirstReplyWait())
	}
	c, err = load(t, good+"first_reply = \"20m\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Model.FirstReplyWait() != 20*time.Minute {
		t.Errorf("set = %s", c.Model.FirstReplyWait())
	}
	for _, v := range []string{"soon", "0s", "-1m"} {
		if _, err := load(t, good+"first_reply = \""+v+"\"\n"); err == nil || !strings.Contains(err.Error(), "[model] first_reply") {
			t.Errorf("%q: %v", v, err)
		}
	}
}
