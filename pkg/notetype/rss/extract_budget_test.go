package rss

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// nestedCandidateDoc builds a body with depth nested candidate <div>s whose
// innermost div wraps rows <p> siblings carrying the chunk text. Every div
// is a readability candidate whose subtree contains the whole row set — the
// overlapping-subtree shape that made the old per-candidate DFS scans
// quadratic (M-18). Depth stays below the HTML parser's 512 open-element
// limit so the document still parses.
func nestedCandidateDoc(depth, rows int, chunk string) []byte {
	var b strings.Builder
	b.WriteString("<html><body>")
	for i := 0; i < depth; i++ {
		b.WriteString("<div>")
	}
	for i := 0; i < rows; i++ {
		b.WriteString("<p>")
		b.WriteString(chunk)
		b.WriteString("</p>")
	}
	for i := 0; i < depth; i++ {
		b.WriteString("</div>")
	}
	b.WriteString("</body></html>")
	return []byte(b.String())
}

func parseBody(t *testing.T, doc []byte) *html.Node {
	t.Helper()
	parsed, err := html.Parse(strings.NewReader(string(doc)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	body := findTag(parsed, "body")
	if body == nil {
		t.Fatal("no body in test document")
	}
	return body
}

// The memoized index must agree with the single-subtree helpers on every
// node — that is what keeps extraction output identical on normal pages.
func TestTextIndexMatchesSingleSubtreeHelpers(t *testing.T) {
	doc := []byte(`<html><body><div class="wrap">
		<div class="sidebar"><a href="/l1">link one text</a><p>plain <b>bold</b> text</p></div>
		<div class="content"><p>Content paragraph <a href="/x">with a link</a> inside.</p></div>
		<script>var ignored = 1;</script>
	</div></body></html>`)
	parsed, err := html.Parse(strings.NewReader(string(doc)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	idx := newTextIndex(0)
	var check func(*html.Node)
	check = func(n *html.Node) {
		if got, want := idx.textLength(n), nodeTextLen(n); got != want {
			t.Errorf("textLength(%s) = %d, want %d", n.Data, got, want)
		}
		if got, want := idx.linkLengthOut(n), nodeTextLenInLinks(n); got != want {
			t.Errorf("linkLengthOut(%s) = %d, want %d", n.Data, got, want)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			check(c)
		}
	}
	check(parsed)
	if idx.aborted {
		t.Error("unlimited index must never abort")
	}
}

// Scoring overlapping candidate subtrees must spend visits linearly in the
// node count (memoization), not quadratically in the candidate count.
func TestReadabilityBestVisitsScaleLinearly(t *testing.T) {
	const depth = 500
	const rows = 500
	chunk := strings.Repeat("word ", 60) // ~300 chars per row
	body := parseBody(t, nestedCandidateDoc(depth, rows, chunk))

	nodes := 0
	var count func(*html.Node)
	count = func(n *html.Node) {
		nodes++
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			count(c)
		}
	}
	count(body)

	idx := newTextIndex(scoringVisitBudget)
	best := readabilityBest(body, idx)
	if best == nil {
		t.Fatal("readabilityBest returned nil on a text-bearing document")
	}
	if idx.aborted {
		t.Fatalf("scoring aborted on a %d-node document (visits=%d)", nodes, idx.visits)
	}
	// Memoized: each node is computed once per length kind. The old
	// per-candidate DFS spent ~candidates x subtree nodes here (~500 x
	// 1500 x 2 = 1.5M visits at this shape); allow a generous linear bound.
	if idx.visits > 4*nodes+100 {
		t.Errorf("visits = %d for %d nodes, want linear (quadratic scoring regressed)", idx.visits, nodes)
	}
}

// When the visit budget is exhausted, scoring must abort promptly and fall
// back to a candidate instead of walking the hostile tree.
func TestReadabilityBestBudgetAbortsToFallback(t *testing.T) {
	chunk := strings.Repeat("word ", 60)
	body := parseBody(t, nestedCandidateDoc(500, 500, chunk))

	idx := newTextIndex(50)
	best := readabilityBest(body, idx)
	if !idx.aborted {
		t.Fatal("tiny budget on a large candidate tree must abort scoring")
	}
	if idx.visits > 51 {
		t.Errorf("visits = %d, want at most budget+1 (51)", idx.visits)
	}
	if best == nil {
		t.Fatal("aborted scoring must fall back to a candidate, got nil")
	}
}

// End to end: a hostile overlapping-candidate document inside the fetch cap
// must complete quickly and still return a result (M-18 regression). The
// old code spent ~100M subtree visits here; the budgeted index caps it.
func TestExtractArticleHostileCandidatesCompletesQuickly(t *testing.T) {
	const depth = 500
	const rows = 50000
	chunk := "word " // 50000 rows x ~12 bytes stays inside the 2 MiB fetch cap
	doc := nestedCandidateDoc(depth, rows, chunk)
	if len(doc) > 2<<20 {
		t.Fatalf("test document %d bytes exceeds the 2 MiB fetch cap", len(doc))
	}

	start := time.Now()
	text, ok := extractArticle(doc)
	elapsed := time.Since(start)

	if !ok {
		t.Fatal("extraction failed on a hostile candidate document")
	}
	if !strings.Contains(text, "word") {
		t.Errorf("extracted text missing the chunk: %.80q", text)
	}
	if elapsed > 10*time.Second {
		t.Errorf("extraction took %s on a hostile document (budget not enforced?)", elapsed)
	}
}
