// SPDX-License-Identifier: AGPL-3.0-or-later

// Package page makes text of a web page, for a model to read.
//
// The page is somebody else's and may have been written to break whatever
// reads it, so it is read in a process apart from the box.
package page

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// markdown converts the part of a page that was chosen. One converter
// serves every call; it keeps no state between them. Cells are not padded:
// alignment is for eyes, and costs a model its window.
var markdown = converter.NewConverter(converter.WithPlugins(
	base.NewBasePlugin(),
	commonmark.NewCommonmarkPlugin(commonmark.WithLinkEmptyContentBehavior(commonmark.LinkBehaviorSkip)),
	table.NewTablePlugin(table.WithCellPaddingBehavior(table.CellPaddingBehaviorNone)),
))

// thinPage is the size below which a page's text is taken to be missing:
// what is left is a title and a cookie notice, and the content was to be
// drawn by scripts this box does not run.
const thinPage = 600

// Elements a model can make nothing of. Images go too: their addresses are
// long, and nothing here can look at one.
var unreadable = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true, "img": true, "picture": true,
	"video": true, "audio": true, "iframe": true, "canvas": true, "object": true, "embed": true, "link": true,
	"meta": true, "button": true, "input": true, "select": true, "textarea": true,
}

// readPage turns a fetched HTML page into the Markdown of what it says.
//
// Where the page marks its content, with a main element or a single
// article, that is taken at its word: the author knows better than any
// scoring what belongs, and a recipe's ingredients in a sidebar inside it
// stay. Where it marks nothing, the article is found the way a browser's
// reader view finds it. Where that makes too little of the page, the page
// is read whole without its menus, header and footer. Each step gives more
// text than the last, so an unusual page is never reduced to none.
func readPage(body []byte, at *url.URL) string {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return string(body)
	}
	domain := ""
	if at != nil {
		domain = at.Scheme + "://" + at.Host
	}
	convert := func(n *html.Node) string {
		md, err := markdown.ConvertNode(n, converter.WithDomain(domain))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(md))
	}
	title := strings.Join(strings.Fields(textOf(find(doc, func(n *html.Node) bool { return n.Data == "title" }))), " ")
	scripts := len(findAll(doc, func(n *html.Node) bool { return n.Data == "script" }))
	data := structuredData(doc)

	// Reader view scores the page as it was sent, so it reads its own copy.
	var reader string
	if article, err := (func() (readability.Article, error) {
		p := readability.NewParser()
		return p.Parse(bytes.NewReader(body), at)
	})(); err == nil && article.Node != nil {
		prune(article.Node, false)
		reader = convert(article.Node)
	}

	prune(doc, false)
	var text string
	if region := marked(doc); region != nil {
		prune(region, true)
		text = convert(region)
	}
	if len(text) < thinPage {
		text = reader
	}
	if len(text) < thinPage {
		if b := find(doc, func(n *html.Node) bool { return n.Data == "body" }); b != nil {
			prune(b, true)
			if whole := convert(b); len(whole) > len(text) {
				text = whole
			}
		}
	}
	// The page's own heading, where it leads, says more than its title.
	if title != "" && !strings.HasPrefix(text, "# ") && !strings.Contains(firstLine(text), title) {
		text = "# " + title + "\n\n" + text
	}
	// A short page is just a short page unless its markup is mostly script.
	if len(text) < thinPage && (len(body) > 20000 || scripts >= 3) {
		// What a script-drawn page still carries in its markup is often
		// the answer: the description written for search engines.
		if data != "" {
			text += "\n\nThe page's text is drawn by scripts, which are not run here. It carries this description of itself:\n\n" + data
		} else {
			text += "\n\n[This page has almost no text of its own. It probably draws its content with scripts, which are not run here.]"
		}
	}
	return strings.TrimSpace(text)
}

// marked returns the element a page marks as its content: its one main
// element, or failing that its one article. A page with several of either
// has not said which is the content.
func marked(doc *html.Node) *html.Node {
	if mains := findAll(doc, func(n *html.Node) bool { return n.Data == "main" || attr(n, "role") == "main" }); len(mains) == 1 {
		return mains[0]
	}
	if articles := findAll(doc, func(n *html.Node) bool { return n.Data == "article" }); len(articles) == 1 {
		return articles[0]
	}
	return nil
}

// prune removes what a model can make nothing of. With furniture set it
// also removes menus everywhere, and banners, footers and sidebars that sit
// directly in the page rather than inside its content.
func prune(root *html.Node, furniture bool) {
	var walk func(n *html.Node, inContent bool)
	walk = func(n *html.Node, inContent bool) {
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			drop := false
			switch c.Type {
			case html.CommentNode:
				drop = true
			case html.ElementNode:
				role := attr(c, "role")
				switch {
				case unreadable[c.Data], has(c, "hidden"), attr(c, "aria-hidden") == "true":
					drop = true
				case furniture && (c.Data == "nav" || role == "navigation"):
					drop = true
				case furniture && !inContent && (c.Data == "header" || c.Data == "footer" || c.Data == "aside" ||
					role == "banner" || role == "contentinfo" || role == "complementary"):
					drop = true
				}
			}
			if drop {
				n.RemoveChild(c)
			} else {
				if c.Type == html.ElementNode && (c.Data == "td" || c.Data == "th") {
					narrow(c)
				}
				if c.Type == html.ElementNode && c.Data == "a" {
					// A link's hover text repeats its words, and a link
					// to elsewhere on the same page leads nowhere a
					// reader of the text can go.
					kept := c.Attr[:0]
					for _, a := range c.Attr {
						if a.Key == "href" && strings.HasPrefix(strings.TrimSpace(a.Val), "#") {
							// Its words stay; it stops being a link.
							c.Data, c.DataAtom = "span", atom.Span
						}
						if a.Key != "title" {
							kept = append(kept, a)
						}
					}
					c.Attr = kept
				}
				walk(c, inContent || c.Type == html.ElementNode && (c.Data == "main" || c.Data == "article"))
			}
			c = next
		}
	}
	walk(root, root.Type == html.ElementNode && (root.Data == "main" || root.Data == "article"))
}

// The most columns and rows one cell is taken to cover. The converter writes
// a cell for each, and pages ask for a thousand to mean "all of them".
const (
	maxColspan = 30
	maxRowspan = 100
)

// narrow lowers what a table cell says it covers to what is worth writing.
func narrow(cell *html.Node) {
	for i, a := range cell.Attr {
		most := maxColspan
		switch a.Key {
		case "rowspan":
			most = maxRowspan
		case "colspan":
		default:
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(a.Val)); err != nil || n > most || n < 1 {
			cell.Attr[i].Val = "1"
			if err == nil && n > most {
				cell.Attr[i].Val = strconv.Itoa(most)
			}
		}
	}
}

// attr is an element's attribute, in lower case, or empty.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.ToLower(strings.TrimSpace(a.Val))
		}
	}
	return ""
}

func has(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func findAll(root *html.Node, match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && match(n) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func find(root *html.Node, match func(*html.Node) bool) *html.Node {
	if all := findAll(root, match); len(all) > 0 {
		return all[0]
	}
	return nil
}

func textOf(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// maxStructured bounds the structured data quoted from one page.
const maxStructured = 12000

// structuredData returns the JSON-LD blocks in a page, compacted. Sites that
// draw themselves with scripts usually still ship one, for search engines:
// a recipe's ingredients and steps, an article's body, a product's price.
func structuredData(doc *html.Node) string {
	var out []string
	size := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "script" && n.FirstChild != nil {
			for _, a := range n.Attr {
				if a.Key == "type" && strings.EqualFold(strings.TrimSpace(a.Val), "application/ld+json") {
					var compact bytes.Buffer
					if json.Compact(&compact, []byte(n.FirstChild.Data)) == nil && size+compact.Len() <= maxStructured {
						size += compact.Len()
						out = append(out, compact.String())
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return strings.Join(out, "\n")
}
