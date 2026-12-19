// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"testing"

	"github.com/TaraTheStar/fintan/internal/llmtest"
)

// Each model is condensed at its own level: one chosen for a very large
// window would condense a small one almost at once.
func TestAConversationIsCondensedAtItsOwnModelsLevel(t *testing.T) {
	d, err := New(Options{
		DataDir: t.TempDir(), Client: &llmtest.Fake{}, Registry: registry(), Log: quiet(),
		ModelName: "large", ContextWindow: 1000000, CompactAt: 40,
		Others: []Model{
			{Name: "small", ContextWindow: 32000, Client: &llmtest.Fake{}},
			{Name: "middling", ContextWindow: 128000, CompactAt: 80, Client: &llmtest.Fake{}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	_, h := addPerson(t, d, "Ada")
	conv, err := h.Store.NewConversation(firstPersona(t, h))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model         string
		window, level int
	}{{"", 1000000, 40}, {"small", 32000, 0}, {"middling", 128000, 80}} {
		if err := h.Store.SetConversationModel(conv.ID, tc.model); err != nil {
			t.Fatal(err)
		}
		m, err := h.choose(conv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if m.ContextWindow != tc.window || m.CompactAt != tc.level {
			t.Errorf("%q: window %d condensed at %d, want %d at %d", tc.model, m.ContextWindow, m.CompactAt, tc.window, tc.level)
		}
	}
}
