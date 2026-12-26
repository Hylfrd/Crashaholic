package reference

import (
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/JohannesKaufmann/dom"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"golang.org/x/net/html"
)

func renderHTML(source, pageURL, format string) (title, content string, err error) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return "", "", err
	}
	var remove []*html.Node
	var baseHref string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if _, hidden := dom.GetAttribute(n, "hidden"); hidden {
			remove = append(remove, n)
			continue
		}
		switch n.Data {
		case "title":
			if title == "" && n.Parent.Data == "head" {
				title = clean(dom.CollectText(n), 300)
			}
		case "base":
			if baseHref == "" && n.Parent.Data == "head" {
				baseHref = dom.GetAttributeOr(n, "href", "")
			}
		case "head", "nav", "footer", "script", "style", "noscript", "template", "iframe", "svg":
			remove = append(remove, n)
		}
	}
	if format == "html" {
		return title, source, nil
	}
	for _, n := range remove {
		n.Parent.RemoveChild(n)
	}
	var main, article *html.Node
	articles := 0
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if n.Data == "main" || dom.GetAttributeOr(n, "role", "") == "main" {
			main = n
			break
		}
		if n.Data == "article" {
			article = n
			articles++
		}
	}
	if main != nil {
		doc = main
	} else if articles == 1 {
		doc = article
	}
	if format == "text" {
		return title, pageText(doc), nil
	}
	if format != "markdown" {
		return "", "", errors.New("网页格式须为 markdown、text 或 html")
	}
	if u, e := url.Parse(pageURL); e == nil && baseHref != "" {
		if b, e := u.Parse(baseHref); e == nil && validPageURL(b) {
			pageURL = b.String()
		}
	}
	// Bound repeated expansion of long base URLs before allocating Markdown.
	links := 0
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "table":
			boundTable(n)
		case "a", "img":
			links++
			if links*len(pageURL) > 8*maxPageBytes {
				return "", "", errors.New("网页链接展开后过大")
			}
		}
	}
	conv := converter.NewConverter(converter.WithPlugins(
		base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(),
		table.NewTablePlugin(table.WithCellPaddingBehavior(table.CellPaddingBehaviorMinimal),
			table.WithNewlineBehavior(table.NewlineBehaviorPreserve), table.WithHeaderPromotion(true)),
	))
	md, err := conv.ConvertNode(doc, converter.WithDomain(pageURL))
	return title, string(md), err
}

// The table plugin expands spans and pads every row to the widest row.
// Keep the actual cells, and let oversized sparse tables render row by row.
func boundTable(t *html.Node) {
	rows, width, cells := 0, 0, 0
	for n := range t.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "table":
			return // Nested tables already use the fallback renderer.
		case "tr":
			rows++
			cells = 0
		case "th", "td":
			cells++
			width = max(width, cells)
			for i, a := range n.Attr {
				if a.Key == "rowspan" || a.Key == "colspan" {
					n.Attr[i].Val = "1"
				}
			}
		}
		if rows*width > 65536 {
			t.Attr = []html.Attribute{{Key: "role", Val: "presentation"}}
			return
		}
	}
}

func pageText(doc *html.Node) string {
	var out strings.Builder
	var space rune
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, pre bool) {
		if n.Type == html.TextNode {
			for _, r := range n.Data {
				if !pre && unicode.IsSpace(r) {
					if space == 0 {
						space = ' '
					}
					continue
				}
				if space != 0 && out.Len() > 0 {
					out.WriteRune(space)
				}
				space = 0
				out.WriteRune(r)
			}
			return
		}
		if n.Type != html.ElementNode && n.Type != html.DocumentNode {
			return
		}
		block := dom.NameIsBlockNode(n.Data) || n.Data == "tr" || n.Data == "br"
		if block {
			space = '\n'
		}
		for c := range n.ChildNodes() {
			walk(c, pre || n.Data == "pre")
		}
		if block {
			space = '\n'
		} else if n.Data == "th" || n.Data == "td" {
			space = '\t'
		}
	}
	walk(doc, false)
	return out.String()
}
