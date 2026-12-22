// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"
	"testing"
)

// Arguments that were JSON stay JSON however they are shortened, and anything
// else is left as it was. A call kept as broken JSON wedges the conversation.
func FuzzShrinkArgsJSON(f *testing.F) {
	for _, s := range []string{`{"url":"https://example.com/a","limit":420,"force":true}`, `{"a":["\u00e9\u00e9\u00e9\u00e9",{"b":"<&>"}]}`, `"just a string"`, "not json at all", `{"a":"\xff\xfe"}`, "[]", "null"} {
		f.Add(s, 4)
	}
	f.Fuzz(func(t *testing.T, s string, head int) {
		// The one caller passes a fixed positive length.
		head = max(head%512, -head%512)
		out := shrinkArgsJSON(s, head)
		if !json.Valid([]byte(s)) {
			if out != s {
				t.Fatalf("%q was not JSON and came back as %q", s, out)
			}
			return
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("%q came back as invalid JSON %q", s, out)
		}
	})
}
