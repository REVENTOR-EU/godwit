package mail

import (
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"strings"
)

// WithoutHiddenQuoteImages removes image sources in explicitly hidden subtrees
// before source CIDs are considered for copying into a reply.
func WithoutHiddenQuoteImages(src string) string {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return ""
	}
	type item struct {
		node   *html.Node
		hidden bool
	}
	stack := []item{{doc, false}}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n, hidden := x.node, x.hidden
		if n.Type == html.ElementNode {
			if _, ok := attr(n, "hidden"); ok {
				hidden = true
			}
			if style, ok := attr(n, "style"); ok {
				for _, r := range parseSheet("x{" + style + "}") {
					for _, d := range r.decls {
						v := strings.ToLower(strings.TrimSpace(d.value))
						if d.prop == "display" && v == "none" || d.prop == "visibility" && (v == "hidden" || v == "collapse") {
							hidden = true
						}
					}
				}
			}
			if hidden && n.DataAtom == atom.Img {
				delAttr(n, "src")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			stack = append(stack, item{c, hidden})
		}
	}
	var out inlineWriter
	if html.Render(&out, doc) != nil {
		return ""
	}
	return out.b.String()
}
