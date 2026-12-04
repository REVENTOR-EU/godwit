package mail

import (
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A quoted mail goes through SanitizeCompose, which has no <style> and no
// classes: the formatting a received mail takes from its stylesheet (nearly
// every template does) would be lost. InlineStyles moves that formatting into
// style attributes first, so the quote keeps it through the compose whitelist,
// which still drops everything unsafe (url(), position…) from the result.
//
// Only what can be applied with certainty is: top-level rules of sheets without
// a media condition, with selectors of types, classes and ids joined by
// descendant or child combinators. A selector with anything else (attributes,
// pseudo-classes, sibling combinators…) is left out whole, as is any at-rule.

// InlineStyles is the HTML src with the declarations of its <style> sheets
// written into the style attribute of each element they apply to, before the
// element's own declarations, which win as they do in a browser. src is
// returned as is when it does not parse.
func InlineStyles(src string) string {
	if !strings.Contains(strings.ToLower(src), "<style") {
		return src
	}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return src
	}
	var rules []inlineRule
	total := 0
	walkNodes(doc, func(n *html.Node) {
		if n.Type != html.ElementNode || n.DataAtom != atom.Style {
			return
		}
		if m, _ := attr(n, "media"); strings.TrimSpace(m) != "" && !strings.EqualFold(strings.TrimSpace(m), "all") {
			return
		}
		text := nodeText(n)
		if len(text) > maxCSSBytes {
			text = text[:maxCSSBytes]
		}
		for _, r := range parseSheet(text) {
			if r.at != "" || total >= maxCSSRules {
				continue
			}
			decls := plainDeclarations(r.decls)
			if decls == "" {
				continue
			}
			for _, sel := range strings.Split(r.prelude, ",") {
				if s, ok := parseSelector(sel); ok {
					rules = append(rules, inlineRule{sel: s, decls: decls, order: total})
				}
			}
			total++
		}
	})
	if len(rules) == 0 {
		return src
	}
	slices.SortStableFunc(rules, func(a, b inlineRule) int {
		if a.sel.specificity != b.sel.specificity {
			return a.sel.specificity - b.sel.specificity
		}
		return a.order - b.order
	})
	steps := 0
	over := false
	walkNodes(doc, func(n *html.Node) {
		if over || n.Type != html.ElementNode || n.DataAtom == atom.Style {
			return
		}
		var applied []string
		for _, r := range rules {
			if r.sel.matches(n, &steps) {
				applied = append(applied, r.decls)
			}
			if steps > maxInlineSteps {
				over = true
				return
			}
		}
		if len(applied) == 0 {
			return
		}
		if own, ok := attr(n, "style"); ok && strings.TrimSpace(own) != "" {
			applied = append(applied, strings.TrimSpace(own))
		}
		setAttr(n, "style", strings.Join(applied, " "))
	})
	if over { // too much to match: the quote goes unstyled, as before, not slow
		return src
	}
	var sb strings.Builder
	if err := html.Render(&sb, doc); err != nil {
		return src
	}
	return sb.String()
}

// plainDeclarations is ds as style-attribute text: the allowed properties with
// plain values (!important dropped: the sheet's rank is kept by order).
func plainDeclarations(ds []cssDecl) string {
	var b strings.Builder
	for _, d := range ds {
		if !cssAllowed[d.prop] || !safeValue(d.value) {
			continue
		}
		b.WriteString(d.prop + ":" + d.value + ";")
	}
	return b.String()
}

type inlineRule struct {
	sel   selector
	decls string
	order int
}

// selector is a chain of compounds, the last the subject; combinators[i]
// joins compounds[i] to compounds[i+1] (' ' descendant, '>' child).
type selector struct {
	compounds   []compound
	combinators []byte
	specificity int
}

type compound struct {
	tag, id string
	classes []string
}

func isIdentByte(c byte) bool {
	return c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// parseSelector reads s when it is made only of what InlineStyles applies.
func parseSelector(s string) (selector, bool) {
	var sel selector
	s = strings.TrimSpace(s)
	if s == "" {
		return sel, false
	}
	var cur compound
	inCompound, comb := false, byte(0)
	flush := func() bool {
		if !inCompound {
			return true
		}
		if len(sel.compounds) > 0 {
			if comb == 0 {
				comb = ' '
			}
			sel.combinators = append(sel.combinators, comb)
		}
		sel.compounds = append(sel.compounds, cur)
		cur, inCompound, comb = compound{}, false, 0
		return true
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			flush()
			i++
		case c == '>':
			if !inCompound && len(sel.compounds) == 0 || comb == '>' {
				return sel, false
			}
			flush()
			comb = '>'
			i++
		case c == '.' || c == '#' || isIdentByte(c):
			start := i
			if c == '.' || c == '#' {
				i++
			}
			for i < len(s) && isIdentByte(s[i]) {
				i++
			}
			word := s[start:i]
			if len(word) == 1 && (c == '.' || c == '#') {
				return sel, false
			}
			inCompound = true
			switch c {
			case '.':
				cur.classes = append(cur.classes, word[1:])
				sel.specificity += 10
			case '#':
				if cur.id != "" {
					return sel, false
				}
				cur.id = word[1:]
				sel.specificity += 100
			default:
				if cur.tag != "" || len(cur.classes) > 0 || cur.id != "" {
					return sel, false
				}
				cur.tag = strings.ToLower(word)
				sel.specificity++
			}
		default: // attribute, pseudo, *, sibling combinators, escapes…
			return sel, false
		}
	}
	if inCompound {
		flush()
	}
	if comb != 0 || len(sel.compounds) == 0 {
		return sel, false
	}
	return sel, true
}

func (c compound) matches(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	if c.tag != "" && n.Data != c.tag {
		return false
	}
	if c.id != "" {
		if id, _ := attr(n, "id"); id != c.id {
			return false
		}
	}
	if len(c.classes) > 0 {
		have, _ := attr(n, "class")
		fields := strings.Fields(have)
		for _, want := range c.classes {
			if !slices.Contains(fields, want) {
				return false
			}
		}
	}
	return true
}

// matches reports whether n is selected, matching from the subject outwards.
func (s selector) matches(n *html.Node, steps *int) bool {
	return s.matchFrom(len(s.compounds)-1, n, steps)
}

// maxInlineSteps bounds the work of matching one mail's selectors (compound
// tests): a hostile sheet of long descendant selectors over a deep document
// would otherwise take minutes.
const maxInlineSteps = 10_000_000

func (s selector) matchFrom(i int, n *html.Node, steps *int) bool {
	if *steps++; *steps > maxInlineSteps {
		return false
	}
	if !s.compounds[i].matches(n) {
		return false
	}
	if i == 0 {
		return true
	}
	if s.combinators[i-1] == '>' {
		return n.Parent != nil && s.matchFrom(i-1, n.Parent, steps)
	}
	for p := n.Parent; p != nil; p = p.Parent {
		if s.matchFrom(i-1, p, steps) {
			return true
		}
	}
	return false
}
