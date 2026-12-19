// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	searchTimeout = 20 * time.Second
	searchCap     = 1 << 20 // bytes read from the search service's answer
	searchResults = 8       // results handed to the model
)

// WebSearchTool searches the web through a SearXNG instance the operator
// named. It is registered only when one is configured; a box without one has
// no web search and the persona is told so.
//
// It does not go through the guarded client, and that is on purpose. The
// guard refuses private addresses, and the operator's own search service is
// usually exactly that. The address is fixed by the operator's config, the
// model supplies only the query, and the answer is parsed as JSON, so the
// tool cannot be turned to reach anywhere else.
type WebSearchTool struct {
	// Endpoint is the instance's base URL.
	Endpoint string
	// Client makes the call. Use NewSearchClient to build one that trusts
	// the operator's certificate authority.
	Client *http.Client
}

// NewSearchClient returns a client for the search service. caFile, when set,
// names a PEM file of authorities to trust in addition to the system's, for
// an instance behind a private one.
func NewSearchClient(caFile string) (*http.Client, error) {
	c := &http.Client{Timeout: searchTimeout}
	if caFile == "" {
		return c, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("search ca_file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("search ca_file %s holds no certificate", caFile)
	}
	c.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	return c, nil
}

func (WebSearchTool) Name() string { return "web_search" }
func (WebSearchTool) Description() string {
	return "Search the web and return the top results as title, address and a short excerpt. Follow up with web_fetch to read a result."
}
func (WebSearchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "What to search for"},
		},
		"required": []string{"query"},
	}
}

func (t WebSearchTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	query, err := strArg(args, "query")
	if err != nil {
		return Result{}, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return Result{}, fmt.Errorf("the query is empty")
	}
	base, err := url.Parse(t.Endpoint)
	if err != nil || base.Host == "" {
		return Result{}, fmt.Errorf("web search is misconfigured on this box")
	}
	u := base.JoinPath("search")
	u.RawQuery = url.Values{"q": {query}, "format": {"json"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/json")
	client := t.Client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		// The transport error quotes the URL, query included; the model
		// already knows what it asked, and the journal should not.
		return Result{}, fmt.Errorf("the search service could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("the search service answered %s", resp.Status)
	}
	var out struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, searchCap)).Decode(&out); err != nil {
		return Result{}, fmt.Errorf("the search service's answer was not readable")
	}
	if len(out.Results) == 0 {
		return Result{LLMOutput: "The search found nothing."}, nil
	}
	var b strings.Builder
	for i, r := range out.Results {
		if i == searchResults {
			break
		}
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, oneLine(r.Title), r.URL)
		if c := oneLine(r.Content); c != "" {
			fmt.Fprintf(&b, "   %s\n", clipRunes(c, 300))
		}
	}
	return Result{LLMOutput: b.String()}, nil
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
