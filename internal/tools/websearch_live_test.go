// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestWebSearchAgainstARealInstance checks the tool against a real search
// service, which is the only way to know its JSON is still the shape this
// tool reads. It runs only when pointed at one:
//
//	FINTAN_TEST_SEARXNG=https://search.internal.example \
//	FINTAN_TEST_SEARXNG_CA=/path/to/ca.pem go test ./internal/tools -run RealInstance
func TestWebSearchAgainstARealInstance(t *testing.T) {
	endpoint := os.Getenv("FINTAN_TEST_SEARXNG")
	if endpoint == "" {
		t.Skip("FINTAN_TEST_SEARXNG is not set")
	}
	client, err := NewSearchClient(os.Getenv("FINTAN_TEST_SEARXNG_CA"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := WebSearchTool{Endpoint: endpoint, Client: client}.Run(
		context.Background(), map[string]any{"query": "golang context package"}, &Context{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.LLMOutput, "http") {
		t.Fatalf("no results: %+v", res)
	}
	t.Logf("%.400s", res.LLMOutput)
}
