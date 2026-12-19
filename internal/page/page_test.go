// SPDX-License-Identifier: AGPL-3.0-or-later

package page

import (
	"net/url"
	"strings"
	"testing"
)

// A page's menus, banner and footer come first and are longer than what it
// says. The content is what a persona asked for.
func TestReadPageKeepsTheContentAndDropsTheFurniture(t *testing.T) {
	menu := strings.Repeat(`<li><a href="/shop" title="Shop">Shop Flours &amp; Mixes</a></li>`, 200)
	recipe := `<h1>Quick Brownies</h1><p>Baker&#039;s note: don&rsquo;t overbake. See <a href="/tips">our tips</a> and <a href="#notes">the notes</a>.</p>` +
		`<img src="/a-very-long-address.jpg" alt="brownies"><aside><h2>Ingredients</h2><ul><li>2 cups sugar</li><li>4 eggs</li></ul></aside>` +
		strings.Repeat(`<p>Stir until smooth, then pour into the pan and bake.</p>`, 12)
	foot := `<footer><p>Our Locations</p><form><input value="a > b"><button>Subscribe</button></form></footer>`
	script := `<script>if (a < b) { document.write("<p>injected</p>"); }</script>`
	at, _ := url.Parse("https://mill.example/recipes/brownies")

	for name, page := range map[string]string{
		"marked with main":    `<html><head><title>Quick Brownies | A Mill</title>` + script + `</head><body><header><nav><ul>` + menu + `</ul></nav></header><main><nav>` + menu + `</nav>` + recipe + `</main><aside>Our Locations</aside>` + foot + `</body></html>`,
		"marked with article": `<html><body><nav>` + menu + `</nav><div><article>` + recipe + `</article></div>` + foot + script + `</body></html>`,
	} {
		got := readPage([]byte(page), at)
		for _, want := range []string{"# Quick Brownies", "Baker's note: don’t overbake.", "[our tips](https://mill.example/tips) and the notes.", "## Ingredients", "- 2 cups sugar\n- 4 eggs", "Stir until smooth"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q in %q", name, want, clipFor(got))
			}
		}
		for _, not := range []string{"Shop Flours", "Our Locations", "Subscribe", "injected", "document.write", "&amp;", "&#039;", "a-very-long-address", "a > b"} {
			if strings.Contains(got, not) {
				t.Errorf("%s: %q survived in %q", name, not, clipFor(got))
			}
		}
	}
}

// A page that marks nothing is read the way a reader view reads it, and one
// that defeats that is read whole, never reduced to nothing.
func TestReadPageWithoutMarkedContent(t *testing.T) {
	body := strings.Repeat("<p>The opening hours changed this week, and the library now closes at six on Fridays.</p>", 12)
	menu := strings.Repeat(`<li><a href="/x">Departments</a></li>`, 60)
	for name, page := range map[string]string{
		"an unmarked article":       `<html><head><title>Hours</title></head><body><nav><ul>` + menu + `</ul></nav><div id="content"><h1>Hours</h1>` + body + `</div><footer>Contact the council</footer></body></html>`,
		"two mains, so neither":     `<body><main>` + body + `</main><main><p>Second.</p></main></body>`,
		"a main too short to be it": `<body><main>Loading</main><div>` + body + `</div></body>`,
		"a tag that never ends":     `<body>` + body + `<a href="x`,
		"no markup at all":          strings.Repeat("The opening hours changed this week. ", 30),
	} {
		got := readPage([]byte(page), nil)
		if !strings.Contains(got, "opening hours changed") {
			t.Errorf("%s: the text was lost: %q", name, clipFor(got))
		}
		if strings.Contains(got, "Departments") {
			t.Errorf("%s: the menu survived: %q", name, clipFor(got))
		}
	}
}

// A page drawn by scripts has no text to return. It says so, and gives the
// description of itself that such pages still carry.
func TestReadPageSaysWhenScriptsDrawThePage(t *testing.T) {
	scripts := strings.Repeat(`<script src="/app.js"></script>`, 4)
	ld := `<script type="application/ld+json">{ "@type": "Recipe", "name": "Quick Brownies",
		"recipeIngredient": ["2 cups sugar", "4 eggs"] }</script>`
	got := readPage([]byte(`<html><head><title>Brownies</title>`+ld+`</head><body><div id="root"></div>`+scripts+`</body></html>`), nil)
	if !strings.Contains(got, "drawn by scripts") || !strings.Contains(got, `"recipeIngredient":["2 cups sugar","4 eggs"]`) {
		t.Errorf("a script-drawn page with a description: %q", got)
	}
	got = readPage([]byte(`<html><head><title>App</title></head><body><div id="root"></div>`+scripts+`</body></html>`), nil)
	if !strings.Contains(got, "draws its content with scripts") {
		t.Errorf("a script-drawn page with nothing: %q", got)
	}
	// A page that is simply short is not accused of anything.
	if got := readPage([]byte(`<html><body><p>Closed today.</p></body></html>`), nil); strings.Contains(got, "scripts") || !strings.Contains(got, "Closed today.") {
		t.Errorf("a short page: %q", got)
	}
}

func clipFor(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
