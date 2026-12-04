package mail

import (
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"strings"
)

// ProjectQuoteImages keeps only compose-safe references visible under the
// supported stylesheet cascade. Visibility survives inlining only long enough
// to make that decision, then the ordinary compose sanitizer removes it.
func ProjectQuoteImages(src string, cids map[string]bool) string {
	return SanitizeDraft(WithoutHiddenQuoteImages(inlineStyles(src, true)), cids)
}

// WithoutHiddenQuoteImages removes image sources in explicitly hidden subtrees
// before source CIDs are considered for copying into a reply.
func WithoutHiddenQuoteImages(src string) string {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return ""
	}
	type item struct {
		node       *html.Node
		hidden     bool
		visibility string
	}
	stack := []item{{node: doc, visibility: "visible"}}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n, hidden, visibility := x.node, x.hidden, x.visibility
		if n.Type == html.ElementNode {
			if _, ok := attr(n, "hidden"); ok {
				hidden = true
			}
			if style, ok := attr(n, "style"); ok {
				values, important := map[string]string{}, map[string]bool{}
				for _, r := range parseSheet("x{" + style + "}") {
					for _, d := range r.decls {
						if d.prop != "display" && d.prop != "visibility" {
							continue
						}
						if important[d.prop] && !d.important {
							continue
						}
						values[d.prop] = strings.ToLower(strings.TrimSpace(d.value))
						important[d.prop] = d.important
					}
				}
				if values["display"] == "none" {
					hidden = true
				}
				switch v := values["visibility"]; v {
				case "visible", "hidden", "collapse":
					visibility = v
				case "initial":
					visibility = "visible"
				}
			}
			if (hidden || visibility == "hidden" || visibility == "collapse") && n.DataAtom == atom.Img {
				delAttr(n, "src")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			stack = append(stack, item{node: c, hidden: hidden, visibility: visibility})
		}
	}
	var out inlineWriter
	if html.Render(&out, doc) != nil {
		return ""
	}
	return out.b.String()
}
