// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// attach sends a file's bytes as the page does: the name in the address and
// the bytes as the body.
func (b *browser) attach(conversation, name string, body []byte) reply {
	b.r.t.Helper()
	req := b.request(http.MethodPost, "/api/conversations/"+conversation+"/files?name="+url.QueryEscape(name), nil)
	req.Body = http.NoBody
	if body != nil {
		req = b.request(http.MethodPost, "/api/conversations/"+conversation+"/files?name="+url.QueryEscape(name), nil)
		req.Body = nopCloser{bytes.NewReader(body)}
		req.ContentLength = int64(len(body))
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	return b.send(req)
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

func (b *browser) download(conversation, path string) reply {
	b.r.t.Helper()
	return b.get("/api/conversations/" + conversation + "/files/download?path=" + url.QueryEscape(path))
}

func (b *browser) folder(conversation, folder string) reply {
	b.r.t.Helper()
	return b.get("/api/conversations/" + conversation + "/files?folder=" + url.QueryEscape(folder))
}

func (b *browser) downloadFolder(conversation, path string) reply {
	b.r.t.Helper()
	return b.get("/api/conversations/" + conversation + "/files/download-folder?path=" + url.QueryEscape(path))
}

// files is every file of both directories, found as a person would find
// them: by opening each folder.
func (b *browser) files(conversation string) string {
	b.r.t.Helper()
	var out []string
	for folders := []string{"/work", "/keep"}; len(folders) > 0; folders = folders[1:] {
		for _, f := range b.ok(b.folder(conversation, folders[0])).list("files") {
			s := f["path"].(string)
			if f["folder"] == true {
				folders = append(folders, s)
				continue
			}
			if f["kept"] == true {
				s += " (kept)"
			}
			out = append(out, s)
		}
	}
	// The order is the container's to choose; here it is by name.
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// A file goes into a conversation's container from the page and comes out
// of it as a download, and neither passes through the model.
func TestAFileIsAttachedAndDownloaded(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))

	body := bytes.Repeat([]byte("a,b,c\n"), 100000) // larger than a message may be
	rp := ada.ok(ada.attach(c, "figures 2026.csv", body))
	if rp.str("path") != "/work/figures 2026.csv" {
		t.Fatalf("attached at %q", rp.str("path"))
	}
	// A name is a name: whatever directory it claims is dropped.
	if rp := ada.ok(ada.attach(c, "../../etc/cron.d/x", []byte("x"))); rp.str("path") != "/work/....etccron.dx" {
		t.Errorf("a name with a path in it was attached at %q", rp.str("path"))
	}
	for _, name := range []string{"", "..", "\x00", strings.Repeat("n", 300)} {
		if rp := ada.attach(c, name, []byte("x")); rp.status != http.StatusBadRequest {
			t.Errorf("a file named %q: %d", name, rp.status)
		}
	}
	if got := ada.files(c); got != "/work/....etccron.dx, /work/figures 2026.csv" {
		t.Errorf("files = %q", got)
	}
	if len(r.model.Requests) != 0 {
		t.Error("attaching a file sent something to the model")
	}

	// It comes out as a file to save, of a type nothing renders.
	rp = ada.download(c, "/work/figures 2026.csv")
	if rp.status != http.StatusOK || !bytes.Equal(rp.raw, body) {
		t.Fatalf("download: %d, %d bytes", rp.status, len(rp.raw))
	}
	for header, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     "attachment; filename*=UTF-8''figures%202026.csv",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox; default-src 'none'",
	} {
		if got := rp.header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}

	// Only what is under the container's two directories, and only what is
	// there.
	for path, want := range map[string]int{
		"/etc/passwd":             http.StatusBadRequest,
		"/work/../etc/passwd":     http.StatusBadRequest,
		"/proc/self/environ":      http.StatusBadRequest,
		"":                        http.StatusBadRequest,
		"/work/nothing-here.txt":  http.StatusNotFound,
		"/keep/nothing-here.txt":  http.StatusNotFound,
		"/work/figures 2026.csv/": http.StatusBadRequest,
	} {
		if rp := ada.download(c, path); rp.status != want {
			t.Errorf("download %q: %d, want %d", path, rp.status, want)
		}
	}

	// Nobody else's, the operator's included, and nobody without a
	// container.
	gc := grace.newConversation(grace.personaID("Hopper"))
	for name, rp := range map[string]reply{
		"another person lists":          grace.get("/api/conversations/" + c + "/files"),
		"another person downloads":      grace.download(c, "/work/figures 2026.csv"),
		"another person attaches":       grace.attach(c, "x", []byte("x")),
		"somebody with none lists":      grace.get("/api/conversations/" + gc + "/files"),
		"somebody with none attaches":   grace.attach(gc, "x", []byte("x")),
		"somebody with none downloads":  grace.download(gc, "/work/x"),
		"a disposable conversation":     ada.attach(ada.newDisposable(ada.personaID("Wren")), "x", []byte("x")),
		"a file larger than is allowed": ada.attach(c, "big", make([]byte, maxAttach+1)),
	} {
		if rp.status/100 == 2 {
			t.Errorf("%s: %d", name, rp.status)
		}
	}
	// With the conversation, the file is gone.
	ada.ok(ada.post("/api/conversations/"+c+"/end", map[string]string{}))
	if rp := ada.download(c, "/work/figures 2026.csv"); rp.status != http.StatusConflict {
		t.Errorf("a download from an ended conversation: %d", rp.status)
	}
}

// A folder is listed by itself, with what is in its folders left for when
// they are opened, and comes out as one archive.
func TestAFolderIsOpenedAndDownloaded(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	c := ada.newConversation(ada.personaID("Wren"))
	for path, body := range map[string]string{"/work/glaze & co/.git/HEAD": "ref", "/work/glaze & co/main.go": "package main", "/work/notes": "x", "/keep/recipe": "oolong"} {
		if err := r.putFile(ada, c, path, body); err != nil {
			t.Fatal(err)
		}
	}
	names := func(folder string) string {
		t.Helper()
		var out []string
		for _, f := range ada.ok(ada.folder(c, folder)).list("files") {
			s := f["name"].(string)
			if f["folder"] == true {
				s += "/"
			}
			out = append(out, s)
		}
		return strings.Join(out, ", ")
	}
	for folder, want := range map[string]string{"": "glaze & co/, notes", "/work": "glaze & co/, notes", "/work/glaze & co": ".git/, main.go", "/keep": "recipe"} {
		if got := names(folder); got != want {
			t.Errorf("%q holds %q, want %q", folder, got, want)
		}
	}

	rp := ada.downloadFolder(c, "/work/glaze & co")
	if rp.status != http.StatusOK || !bytes.HasPrefix(rp.raw, []byte{0x1f, 0x8b}) {
		t.Fatalf("download: %d, %d bytes", rp.status, len(rp.raw))
	}
	for header, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     "attachment; filename*=UTF-8''glaze%20&%20co.tar.gz",
		"Content-Security-Policy": "sandbox; default-src 'none'",
	} {
		if got := rp.header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	for path, want := range map[string]int{
		"/etc": http.StatusBadRequest, "/work/../etc": http.StatusBadRequest, "/": http.StatusBadRequest, "/work/": http.StatusBadRequest,
		"/work/nothing-here": http.StatusNotFound,
	} {
		if rp := ada.folder(c, path); rp.status != want {
			t.Errorf("list %q: %d, want %d", path, rp.status, want)
		}
		if rp := ada.downloadFolder(c, path); rp.status != want {
			t.Errorf("download %q: %d, want %d", path, rp.status, want)
		}
	}
	if rp := grace.downloadFolder(c, "/work"); rp.status/100 == 2 {
		t.Errorf("another person downloads the folder: %d", rp.status)
	}
	if rp := ada.touch("kept.delete", map[string]string{"conversation": c, "path": "/keep"}); rp.status/100 == 2 {
		t.Error("the kept directory was deleted as if it were a file in it")
	}
}

// The kept directory is a person's: in each of their conversations, with
// any persona, in nobody else's, and deleted from only with a touch.
func TestTheKeptDirectoryIsAPersonsOwn(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	r.give(ada, ada)
	r.give(ada, grace)
	work := ada.newPersona("Work", "")
	c1 := ada.newConversation(ada.personaID("Wren"))
	c2 := ada.newConversation(work)
	gc := grace.newConversation(grace.personaID("Hopper"))

	// The stand-in container has no shell to write with, so the files are
	// put where a command would have put them.
	put := func(b *browser, conversation, path, body string) {
		t.Helper()
		if err := r.putFile(b, conversation, path, body); err != nil {
			t.Fatal(err)
		}
	}
	put(ada, c1, "/keep/recipe.md", "oolong, 90 degrees")
	put(ada, c1, "/keep/old.md", "stale")
	put(ada, c1, "/work/scratch", "x")
	put(grace, gc, "/keep/hers.md", "grace's")

	if got := ada.files(c2); got != "/keep/old.md (kept), /keep/recipe.md (kept)" {
		t.Errorf("in the person's next conversation, with another persona: %q", got)
	}
	if rp := ada.download(c2, "/keep/recipe.md"); string(rp.raw) != "oolong, 90 degrees" {
		t.Errorf("a kept file downloaded from another conversation: %d %q", rp.status, rp.raw)
	}
	if got := grace.files(gc); got != "/keep/hers.md (kept)" {
		t.Errorf("another person's container holds %q", got)
	}

	// Deleting takes a touch that names the file; a file of the
	// conversation's own is not deleted this way at all.
	begin := ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "kept.delete", "params": map[string]string{"conversation": c2, "path": "/keep/old.md"}}))
	if sum := begin.str("summary"); !strings.Contains(sum, `"old.md"`) || !strings.Contains(sum, "every conversation of yours") {
		t.Errorf("the approval says %q", sum)
	}
	if got := ada.files(c1); !strings.Contains(got, "/keep/old.md") {
		t.Fatal("beginning an approval deleted the file")
	}
	for _, path := range []string{"/work/scratch", "/keep/../work/scratch", "/etc/passwd", "/keep"} {
		if rp := ada.touch("kept.delete", map[string]string{"conversation": c1, "path": path}); rp.status/100 == 2 {
			t.Errorf("kept.delete accepted %q", path)
		}
	}
	ada.ok(ada.touch("kept.delete", map[string]string{"conversation": c2, "path": "/keep/old.md"}))
	if got := ada.files(c1); got != "/keep/recipe.md (kept), /work/scratch" {
		t.Errorf("after deleting one kept file: %q", got)
	}

	// A device limited to some personas sees what its conversation holds
	// and deletes nothing from what every persona shares.
	phone := r.addDevice(ada, "phone")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{work}}))
	if got := phone.files(c2); got != "/keep/recipe.md (kept)" {
		t.Errorf("a limited device lists %q", got)
	}
	for _, action := range []string{"kept.delete", "kept.delete-folder", "kept.empty"} {
		if rp := phone.touch(action, map[string]string{"conversation": c2, "path": "/keep/recipe.md"}); rp.status != http.StatusForbidden {
			t.Errorf("a limited device's %s: %d", action, rp.status)
		}
	}

	// A folder goes whole, by a touch that says so, and nothing else with it.
	put(ada, c1, "/keep/repo/.git/HEAD", "ref")
	put(ada, c1, "/keep/repo/main.go", "package main")
	put(ada, c1, "/keep/repository", "a file")
	begin = ada.ok(ada.post("/api/touch/begin", map[string]any{"action": "kept.delete-folder", "params": map[string]string{"conversation": c2, "path": "/keep/repo"}}))
	if sum := begin.str("summary"); !strings.Contains(sum, `the folder "repo"`) || !strings.Contains(sum, "everything in it") {
		t.Errorf("the approval says %q", sum)
	}
	for _, path := range []string{"/keep", "/keep/", "/work", "/work/x", "/keep/../work", "/etc"} {
		if rp := ada.touch("kept.delete-folder", map[string]string{"conversation": c1, "path": path}); rp.status/100 == 2 {
			t.Errorf("kept.delete-folder accepted %q", path)
		}
	}
	ada.ok(ada.touch("kept.delete-folder", map[string]string{"conversation": c2, "path": "/keep/repo"}))
	if got := ada.files(c1); got != "/keep/recipe.md (kept), /keep/repository (kept), /work/scratch" {
		t.Errorf("after deleting one kept folder: %q", got)
	}
	ada.ok(ada.touch("kept.delete", map[string]string{"conversation": c2, "path": "/keep/repository"}))

	// It outlives the conversations, and emptying it takes a touch and
	// touches nobody else's.
	ada.ok(ada.post("/api/conversations/"+c1+"/end", map[string]string{}))
	ada.ok(ada.post("/api/conversations/"+c2+"/end", map[string]string{}))
	c3 := ada.newConversation(work)
	if got := ada.files(c3); got != "/keep/recipe.md (kept)" {
		t.Fatalf("in a conversation begun after the others ended: %q", got)
	}
	ada.ok(ada.touch("kept.empty", map[string]string{}))
	if got := ada.files(c3); got != "" {
		t.Errorf("after emptying: %q", got)
	}
	if got := grace.files(gc); got != "/keep/hers.md (kept)" {
		t.Errorf("emptying one person's kept directory left another's as %q", got)
	}
}

// putFile writes a file in a conversation's container as a command run
// there would, which the stand-in has no shell to do.
func (r *rig) putFile(b *browser, conversation, path, body string) error {
	// Listing makes the container, as a first command would.
	b.files(conversation)
	for name, spec := range r.cells.Containers() {
		if spec.Conversation == conversation {
			return r.cells.Put(context.Background(), name, path, strings.NewReader(body))
		}
	}
	return fmt.Errorf("no container for conversation %s", conversation)
}
