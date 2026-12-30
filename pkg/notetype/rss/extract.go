package rss

import (
	"bytes"
	"io"
	"strings"

	"golang.org/x/net/html"
)

// readAllLimited reads at most limit bytes from r.
func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, limit))
}

// skipTextTags elements never contribute to article text.
var skipTextTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true,
	"iframe": true, "svg": true, "form": true, "button": true, "select": true,
	"nav": true, "aside": true, "header": true, "footer": true,
}

// blockTags introduce line breaks in the rendered text.
var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "table": true, "tr": true, "section": true,
	"article": true, "hr": true, "dl": true, "dd": true, "dt": true,
}

// candidateTags are the block containers readability-lite considers.
var candidateTags = map[string]bool{
	"div": true, "section": true, "article": true, "main": true, "td": true, "body": true,
}

// htmlToText converts an HTML fragment or document to plain text: skipped
// elements are dropped, block tags break lines, entities are decoded, and
// output collapses to paragraphs capped at defaultFeedLength runes.
func htmlToText(fragment string) string {
	fragment = strings.TrimSpace(fragment)
	if fragment == "" || !strings.Contains(fragment, "<") {
		return fragment
	}
	doc, err := html.Parse(strings.NewReader(fragment))
	if err != nil {
		return clipRunes(fragment, defaultFeedLength)
	}
	var b strings.Builder
	writeNodeText(&b, doc)
	return collapseParagraphs(b.String(), defaultFeedLength)
}

// writeNodeText DFS-writes an element tree as text. Text nodes are written
// raw (whitespace collapses later); only block-level elements break lines,
// so inline markup like <b> stays inside the sentence.
func writeNodeText(b *strings.Builder, n *html.Node) {
	if n.Type == html.TextNode {
		b.WriteString(n.Data)
		return
	}
	if n.Type != html.ElementNode {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			writeNodeText(b, c)
		}
		return
	}
	if skipTextTags[n.Data] {
		return
	}
	if blockTags[n.Data] {
		b.WriteString("\n")
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		writeNodeText(b, c)
	}
	if blockTags[n.Data] {
		b.WriteString("\n")
	}
}

// scoringVisitBudget caps the node visits one document's readability
// scoring may perform (M-18): scoring every candidate with two full-subtree
// DFS passes made nested candidate divs quadratic — ~10^10 node visits on a
// hostile page within the 2 MiB fetch cap. Memoization (below) keeps normal
// pages linear; the budget bounds the pathological tail and aborts scoring,
// which then falls back to the best candidate found so far.
const scoringVisitBudget = 200000

// textIndex memoizes subtree text lengths per document so each node's text
// is computed once, and counts node visits against a per-document budget.
// A budget <= 0 means unlimited (single-subtree helper use). Once the
// budget is exhausted the index is aborted: uncached computations report 0
// and callers stop scoring.
type textIndex struct {
	textLen map[*html.Node]int
	linkIn  map[*html.Node]int // subtree text length assuming the node sits inside an <a>
	linkOut map[*html.Node]int // subtree text length within <a> elements, root not in a link
	visits  int
	budget  int
	aborted bool
}

func newTextIndex(budget int) *textIndex {
	return &textIndex{
		textLen: make(map[*html.Node]int),
		linkIn:  make(map[*html.Node]int),
		linkOut: make(map[*html.Node]int),
		budget:  budget,
	}
}

// spend records one node visit; it reports false once the budget is spent.
func (idx *textIndex) spend() bool {
	if idx.aborted {
		return false
	}
	if idx.budget > 0 {
		idx.visits++
		if idx.visits > idx.budget {
			idx.aborted = true
			return false
		}
	}
	return true
}

// textLength returns the combined text length of a subtree (skipping
// non-text elements), memoized per node.
func (idx *textIndex) textLength(n *html.Node) int {
	if v, ok := idx.textLen[n]; ok {
		return v
	}
	if !idx.spend() {
		return 0
	}
	var total int
	switch {
	case n.Type == html.TextNode:
		total = len(strings.TrimSpace(n.Data))
	case n.Type == html.ElementNode && skipTextTags[n.Data]:
		total = 0
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			total += idx.textLength(c)
			if idx.aborted {
				return 0 // aborted: never cache or report a partial sum
			}
		}
	}
	idx.textLen[n] = total
	return total
}

// linkLengthOut returns the combined text length within <a> elements of a
// subtree whose root is not itself inside a link, memoized per node.
func (idx *textIndex) linkLengthOut(n *html.Node) int {
	if v, ok := idx.linkOut[n]; ok {
		return v
	}
	if !idx.spend() {
		return 0
	}
	var total int
	switch {
	case n.Type == html.TextNode:
		total = 0 // outside any link
	case n.Type == html.ElementNode && skipTextTags[n.Data]:
		total = 0
	case n.Type == html.ElementNode && n.Data == "a":
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			total += idx.linkLengthIn(c)
			if idx.aborted {
				return 0
			}
		}
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			total += idx.linkLengthOut(c)
			if idx.aborted {
				return 0
			}
		}
	}
	idx.linkOut[n] = total
	return total
}

// linkLengthIn is linkLengthOut for a subtree that sits inside an <a>:
// all text counts (skip-listed elements still contribute nothing).
func (idx *textIndex) linkLengthIn(n *html.Node) int {
	if v, ok := idx.linkIn[n]; ok {
		return v
	}
	if !idx.spend() {
		return 0
	}
	var total int
	switch {
	case n.Type == html.TextNode:
		total = len(strings.TrimSpace(n.Data))
	case n.Type == html.ElementNode && skipTextTags[n.Data]:
		total = 0
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			total += idx.linkLengthIn(c)
			if idx.aborted {
				return 0
			}
		}
	}
	idx.linkIn[n] = total
	return total
}

// nodeTextLen returns the combined text length of a subtree (skipping
// non-text elements). Single-subtree helper; document scoring uses the
// memoized textIndex instead.
func nodeTextLen(n *html.Node) int {
	return newTextIndex(0).textLength(n)
}

// nodeTextLenInLinks returns the combined text length within <a> elements.
func nodeTextLenInLinks(n *html.Node) int {
	return newTextIndex(0).linkLengthOut(n)
}

// extractArticle extracts readable article text from a full HTML page.
// Preference: <article>, then <main>, then [role=main], then readability-lite
// scoring (text length × link density) over block candidates. Returns
// (text, true) when readable content was found.
func extractArticle(raw []byte) (string, bool) {
	if len(raw) == 0 || !bytes.Contains(bytes.ToLower(raw), []byte("<body")) {
		return "", false
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", false
	}
	body := findTag(doc, "body")
	if body == nil {
		return "", false
	}

	// One memoized, budgeted index per document: every scoring path below
	// shares it, so each node's text is computed at most once per document.
	idx := newTextIndex(scoringVisitBudget)

	content := findFirstText(body, "article", 250, idx)
	if content == nil {
		content = findFirstText(body, "main", 250, idx)
	}
	if content == nil {
		content = findRoleMain(body, 250, idx)
	}
	if content == nil {
		content = readabilityBest(body, idx)
	}
	if content == nil {
		return "", false
	}

	var b strings.Builder
	writeNodeText(&b, content)
	text := collapseParagraphs(b.String(), defaultFeedLength)
	if text == "" {
		return "", false
	}
	return text, true
}

// findTag returns the first descendant element node with the given tag.
func findTag(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findTag(c, tag); found != nil {
			return found
		}
	}
	return nil
}

// findFirstText returns the first descendant element with the given tag whose
// subtree holds at least minLen bytes of text.
func findFirstText(n *html.Node, tag string, minLen int, idx *textIndex) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag && idx.textLength(n) >= minLen {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findFirstText(c, tag, minLen, idx); found != nil {
			return found
		}
	}
	return nil
}

// findRoleMain returns the first element with role="main" attribute holding
// at least minLen bytes of text.
func findRoleMain(n *html.Node, minLen int, idx *textIndex) *html.Node {
	if n.Type == html.ElementNode {
		for _, a := range n.Attr {
			if a.Key == "role" && a.Val == "main" && idx.textLength(n) >= minLen {
				return n
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findRoleMain(c, minLen, idx); found != nil {
			return found
		}
	}
	return nil
}

// readabilityBest scores candidates by text length × (1 - link density) and
// returns the best element with at least minimum readable text. Scoring runs
// against the document's memoized, budgeted index: when the visit budget is
// exhausted (hostile nesting) scoring aborts and the best candidate found so
// far — or the first candidate — is returned instead of hanging.
func readabilityBest(root *html.Node, idx *textIndex) *html.Node {
	type scored struct {
		node  *html.Node
		score float64
	}
	var candidates []scored
	var first *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if idx.aborted {
			return
		}
		if n.Type == html.ElementNode && candidateTags[n.Data] {
			if first == nil {
				first = n
			}
			t := idx.textLength(n)
			if !idx.aborted && t >= 250 {
				links := idx.linkLengthOut(n)
				if !idx.aborted {
					ld := 0.0
					if t > 0 {
						ld = float64(links) / float64(t)
					}
					candidates = append(candidates, scored{n, float64(t) * (1 - ld) * (1 - ld)})
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
			if idx.aborted {
				return
			}
		}
	}
	walk(root)

	var best *scored
	for i := range candidates {
		if best == nil || candidates[i].score > best.score {
			best = &candidates[i]
		}
	}
	if best != nil {
		return best.node
	}
	if idx.aborted && first != nil {
		// The budget ran out before any candidate could be scored: fall
		// back to the first candidate rather than dropping the extraction.
		return first
	}
	return nil
}

// collapseParagraphs trims lines, drops empties, joins with blank lines, and
// caps the result at maxRunes runes.
func collapseParagraphs(s string, maxRunes int) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			out = append(out, line)
		}
	}
	joined := strings.Join(out, "\n\n")
	return clipRunes(joined, maxRunes)
}

// clipRunes caps a string to maxRunes runes without splitting runes.
func clipRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "\n…"
}
