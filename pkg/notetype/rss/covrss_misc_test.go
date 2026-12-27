package rss

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// TestCovrssPenaltyJSONStringNil covers penaltyJSONString's nil-input
// branch: nil entries serialize as an empty JSON array, not "null".
func TestCovrssPenaltyJSONStringNil(t *testing.T) {
	if got := penaltyJSONString(nil); got != "[]" {
		t.Errorf("penaltyJSONString(nil) = %q, want %q", got, "[]")
	}
	if got := penaltyJSONString([]PenaltyEntry{{Phrase: "p", Points: 2, Occurrences: 3}}); !strings.Contains(got, `"phrase":"p"`) {
		t.Errorf("penaltyJSONString(entries) = %q, want the entry JSON", got)
	}
}

// TestCovrssParseRulesWeightsPairWarning covers the weights-rule warning
// for a pair without '=': rule-shaped input that fails to parse surfaces as
// a warning instead of being silently ignored.
func TestCovrssParseRulesWeightsPairWarning(t *testing.T) {
	doc := parseRules("weights: bogus\n")
	if len(doc.Warnings) == 0 || !strings.Contains(doc.Warnings[0], "invalid weights pair") {
		t.Errorf("warnings = %v, want an invalid-weights-pair warning", doc.Warnings)
	}
}

// TestCovrssClampHumansNegative covers clampHumans' lower bound: negative
// humans-affected estimates clamp to zero.
func TestCovrssClampHumansNegative(t *testing.T) {
	if got := clampHumans(-5); got != 0 {
		t.Errorf("clampHumans(-5) = %v, want 0", got)
	}
	if got := clampHumans(2_000_000); got != 1_000_000 {
		t.Errorf("clampHumans(2e6) = %v, want 1e6", got)
	}
	if got := clampHumans(42); got != 42 {
		t.Errorf("clampHumans(42) = %v, want 42", got)
	}
}

// TestCovrssHumansTermZero covers humansTerm's empty-input branch: no
// affected humans means a zero humans term (no log of zero).
func TestCovrssHumansTermZero(t *testing.T) {
	if got := humansTerm(evalMetrics{}); got != 0 {
		t.Errorf("humansTerm(empty) = %v, want 0", got)
	}
	if got := humansTerm(evalMetrics{NowDirect: -1, NowIndirect: -1}); got != 0 {
		t.Errorf("humansTerm(negative) = %v, want 0", got)
	}
}

// TestCovrssCompileFormulaArgListError covers the formula parser's
// argument-list error: a missing comma between arguments is a compile
// error, not a mis-parse.
func TestCovrssCompileFormulaArgListError(t *testing.T) {
	if _, err := CompileFormula("min(1 2)"); err == nil ||
		!strings.Contains(err.Error(), "expected ',' or ')'") {
		t.Errorf("err = %v, want an argument-list error", err)
	}
}

// TestCovrssCompileFormulaNumberError covers the number-parsing error: a
// bare dot is not a number.
func TestCovrssCompileFormulaNumberError(t *testing.T) {
	if _, err := CompileFormula("."); err == nil ||
		!strings.Contains(err.Error(), "invalid number") {
		t.Errorf("err = %v, want an invalid-number error", err)
	}
}

// TestCovrssSafeURLControlChars covers safeURL's control-character reflex:
// browsers strip ASCII control chars while parsing URLs, so any URL
// carrying one is dropped entirely.
func TestCovrssSafeURLControlChars(t *testing.T) {
	for _, raw := range []string{
		"http://example.com/\x01",
		"http://exa\x7fmple.com/",
		"https://example.com/\tpath",
		"https://example.com/\npath",
	} {
		if got := safeURL(raw); got != "" {
			t.Errorf("safeURL(%q) = %q, want dropped", raw, got)
		}
	}
	// A clean URL still passes.
	if got := safeURL("https://example.com/feed"); got != "https://example.com/feed" {
		t.Errorf("safeURL(clean) = %q, want unchanged", got)
	}
}

// TestCovrssParseFeedEmpty covers ParseFeed's empty-input rejection.
func TestCovrssParseFeedEmpty(t *testing.T) {
	if _, err := ParseFeed(nil); err == nil || !strings.Contains(err.Error(), "empty feed") {
		t.Errorf("err = %v, want an empty-feed error", err)
	}
	if _, err := ParseFeed([]byte{}); err == nil {
		t.Error("empty slice: expected an error")
	}
}

// TestCovrssParseFeedUnrecognizedRootButRSS covers the format-sniffing
// fallback: an unrecognized root element (RSS 1.0's rdf:RDF) still parses
// when the RSS shape is inside.
func TestCovrssParseFeedUnrecognizedRootButRSS(t *testing.T) {
	doc := `<?xml version="1.0"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/">
<channel><title>RDF Feed</title>
<item><title>Item One</title><link>https://a.example/1</link></item>
</channel></rdf:RDF>`
	f, err := ParseFeed([]byte(doc))
	if err != nil {
		t.Fatalf("ParseFeed: %v", err)
	}
	if f.Title != "RDF Feed" || len(f.Items) != 1 || f.Items[0].Title != "Item One" {
		t.Errorf("feed = %+v, want the RDF-wrapped RSS content", f)
	}
}

// TestCovrssParseFeedUnrecognizedRootGarbage covers the double-failure
// path: an unrecognized root whose content is not parseable RSS either
// produces the wrapped format error. (Well-formed non-RSS XML decodes into
// the RSS struct without error — encoding/xml is lenient — so the root
// must be malformed to fail.)
func TestCovrssParseFeedUnrecognizedRootGarbage(t *testing.T) {
	if _, err := ParseFeed([]byte(`<?xml version="1.0"?><foo><bar></foo>`)); err == nil ||
		!strings.Contains(err.Error(), "unrecognized feed format") {
		t.Errorf("err = %v, want an unrecognized-format error", err)
	}
}

// TestCovrssParseFeedAtomDecodeError covers the Atom decoder's error
// branch: a malformed Atom document fails with a parse error.
func TestCovrssParseFeedAtomDecodeError(t *testing.T) {
	if _, err := ParseFeed([]byte(`<feed><entry></feed>`)); err == nil ||
		!strings.Contains(err.Error(), "parse Atom") {
		t.Errorf("err = %v, want an Atom parse error", err)
	}
}

// TestCovrssParseFeedOversized covers the parse-size cap: a document beyond
// feedParseLimit is truncated before parsing (and then fails to parse as
// truncated XML — the cap statement is what this test pins).
func TestCovrssParseFeedOversized(t *testing.T) {
	big := []byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>` +
		strings.Repeat(" ", feedParseLimit+1024))
	if _, err := ParseFeed(big); err == nil {
		t.Error("expected a parse error for the truncated oversized document")
	}
}

// TestCovrssLeadingTagBareName covers leadingTag's run-to-end branch: a
// tag name with no terminator character returns the whole remainder.
func TestCovrssLeadingTagBareName(t *testing.T) {
	if got := leadingTag([]byte("<rss")); got != "rss" {
		t.Errorf("leadingTag(<rss) = %q, want %q", got, "rss")
	}
	if got := leadingTag([]byte("no tags here")); got != "" {
		t.Errorf("leadingTag(no tags) = %q, want empty", got)
	}
}

// TestCovrssParseFeedDateEmpty covers parseFeedDate's empty-input branch.
func TestCovrssParseFeedDateEmpty(t *testing.T) {
	if got := parseFeedDate(""); got != "" {
		t.Errorf("parseFeedDate(\"\") = %q, want empty", got)
	}
	if got := parseFeedDate("   "); got != "" {
		t.Errorf("parseFeedDate(spaces) = %q, want empty", got)
	}
	if got := parseFeedDate("not a date"); got != "" {
		t.Errorf("parseFeedDate(garbage) = %q, want empty", got)
	}
}

// TestCovrssExtractArticleNoBody covers extractArticle's rejection of
// content that is not an HTML document at all.
func TestCovrssExtractArticleNoBody(t *testing.T) {
	if _, ok := extractArticle(nil); ok {
		t.Error("nil input: expected no article")
	}
	if _, ok := extractArticle([]byte("just plain text")); ok {
		t.Error("plain text: expected no article")
	}
}

// TestCovrssExtractArticleRoleMain covers the role="main" extraction path:
// without <article>/<main> elements, an element carrying role="main" with
// enough text wins — including when nested (the recursion branch).
func TestCovrssExtractArticleRoleMain(t *testing.T) {
	text := strings.Repeat("Readable article paragraph text. ", 20)
	doc := []byte(`<html><body><div><section role="main"><p>` + text + `</p></section></div></body></html>`)
	extracted, ok := extractArticle(doc)
	if !ok {
		t.Fatal("expected the role=main section to be extracted")
	}
	if !strings.Contains(extracted, "Readable article paragraph") {
		t.Errorf("extracted = %q, want the section text", extracted)
	}
}

// TestCovrssNodeTextLenSkipBranches covers nodeTextLen's walker branches
// directly: non-element nodes recurse, skip-listed elements contribute
// nothing.
func TestCovrssNodeTextLenSkipBranches(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(
		`<html><body><div><script>var x = 1;</script><p>hello world</p></div></body></html>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The document node is a non-element node: its children are walked.
	// The script element is skip-listed: its text is not counted.
	if got := nodeTextLen(doc); got != len("hello world") {
		t.Errorf("nodeTextLen = %d, want %d (script text excluded)", got, len("hello world"))
	}
}

// TestCovrssNodeTextLenInLinksBranches covers nodeTextLenInLinks' walker
// branches: only text inside <a> elements counts, skip-listed elements are
// excluded even inside links.
func TestCovrssNodeTextLenInLinksBranches(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(
		`<html><body><div><a href="/x">link text</a><p>plain text</p>` +
			`<a href="/y"><script>ignored</script>more</a></div></body></html>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// "link text" (9) + "more" (4); "plain text" is outside any link and
	// the script inside the second link is skip-listed.
	if got := nodeTextLenInLinks(doc); got != len("link text")+len("more") {
		t.Errorf("nodeTextLenInLinks = %d, want %d", got, len("link text")+len("more"))
	}
}

// TestCovrssHtmlToTextSkipsAndBlocks covers htmlToText's skip-list and
// block-tag line breaking through the public helper.
func TestCovrssHtmlToTextSkipsAndBlocks(t *testing.T) {
	out := htmlToText(`<div><script>ignore()</script><p>First</p><p>Second</p></div>`)
	if strings.Contains(out, "ignore") {
		t.Errorf("out = %q, script content must be dropped", out)
	}
	if !strings.Contains(out, "First\n\nSecond") {
		t.Errorf("out = %q, want block tags to break paragraphs", out)
	}
}

// TestCovrssAncestorChainBranches covers ancestorChain's termination
// branches: a missing note, a root note (NULL parent), and a corrupt
// self-cycle (which must terminate instead of spinning).
func TestCovrssAncestorChainBranches(t *testing.T) {
	p, d, _ := covrssNewReader(t, "")

	// Missing note → empty chain, no error.
	chain, err := ancestorChain(d.DB, 999999)
	if err != nil || len(chain) != 0 {
		t.Errorf("missing note: chain = %v, err = %v; want empty/nil", chain, err)
	}

	// Root note (NULL parent) → empty chain.
	rootID := plugintest.CreateNote(t, d, "Root", p)
	chain, err = ancestorChain(d.DB, rootID)
	if err != nil || len(chain) != 0 {
		t.Errorf("root note: chain = %v, err = %v; want empty/nil", chain, err)
	}

	// Normal chain: child → parent → root.
	childID := createTestNote(t, d, "Child", "standard", rootID)
	chain, err = ancestorChain(d.DB, childID)
	if err != nil || len(chain) != 1 || chain[0] != rootID {
		t.Errorf("child: chain = %v, err = %v; want [%d]", chain, err, rootID)
	}

	// Corrupt cycle: a note that is its own parent must terminate.
	if _, err := d.Exec(`UPDATE notes SET parent_id = id WHERE id = ?`, childID); err != nil {
		t.Fatalf("create cycle: %v", err)
	}
	chain, err = ancestorChain(d.DB, childID)
	if err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if len(chain) > 2 {
		t.Errorf("cycle chain = %v, want a terminated short chain", chain)
	}

	// Closed DB → the query error propagates.
	if _, err := ancestorChain(covrssClosedDB(t), 1); err == nil {
		t.Error("closed DB: expected an error")
	}
}

// TestCovrssNoteBodyBranches covers noteBody's outcome matrix: no row,
// a row, and a query error.
func TestCovrssNoteBodyBranches(t *testing.T) {
	p, d, noteID := covrssNewReader(t, "")
	ensureUpdates(t, d)

	// No updates row → empty body, no error.
	body, err := noteBody(d.DB, noteID)
	if err != nil || body != "" {
		t.Errorf("no row: body = %q, err = %v; want empty/nil", body, err)
	}

	// Latest row wins.
	setNoteBody(t, d, noteID, "first")
	setNoteBody(t, d, noteID, "second")
	body, err = noteBody(d.DB, noteID)
	if err != nil || body != "second" {
		t.Errorf("two rows: body = %q, err = %v; want second/nil", body, err)
	}

	// Query error (closed DB) propagates with context.
	if _, err := noteBody(covrssClosedDB(t), 1); err == nil ||
		!strings.Contains(err.Error(), "note body") {
		t.Errorf("closed DB: err = %v, want a note-body error", err)
	}
	_ = p
}

// TestCovrssResolvePromptNoteQueryError covers resolvePromptNote's error
// propagation when the notes table is missing entirely.
func TestCovrssResolvePromptNoteQueryError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := resolvePromptNote(bare, 1); err == nil {
		t.Error("bare DB: expected a scope error")
	}
}

// TestCovrssPromptTextBodyReadError covers promptText's degradation when
// the resolved prompt note's body cannot be read (no updates table): the
// default prompt is returned alongside the error.
func TestCovrssPromptTextBodyReadError(t *testing.T) {
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, type TEXT, parent_id INTEGER);
		INSERT INTO notes (id, title, type, parent_id) VALUES (1, 'Reader', 'rss', NULL);
		INSERT INTO notes (id, title, type, parent_id) VALUES (2, 'Prompt', 'rss_prompt', 1)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	ref, prompt, err := promptText(bare, 1)
	if err == nil {
		t.Error("expected a body-read error")
	}
	if prompt != defaultPrompt {
		t.Error("prompt = the custom body, want the default prompt fallback")
	}
	if ref.NoteID != 2 {
		t.Errorf("ref.NoteID = %d, want the resolved prompt note 2", ref.NoteID)
	}
}

// TestCovrssNearestPromptSubtreeMultiple covers the subtree BFS's
// multiple-prompts warning: two rss_prompt children of the reader — the
// lowest id wins and the tie is reported.
func TestCovrssNearestPromptSubtreeMultiple(t *testing.T) {
	p, d, noteID := covrssNewReader(t, "")
	first := makeNote(t, d, "Prompt A", PromptPluginID, noteID)
	makeNote(t, d, "Prompt B", PromptPluginID, noteID)

	ref, err := resolvePromptNote(d.DB, noteID)
	if err != nil {
		t.Fatalf("resolvePromptNote: %v", err)
	}
	if ref.NoteID != first {
		t.Errorf("NoteID = %d, want the lowest id %d", ref.NoteID, first)
	}
	if !strings.Contains(ref.Warning, "multiple RSS Prompt notes") {
		t.Errorf("Warning = %q, want a multiple-prompts warning", ref.Warning)
	}
	_ = p
}

// TestCovrssInitSchemaErrors covers InitSchema's error branches: a closed
// database fails the schema exec, and a name collision on an index fails
// the same exec.
func TestCovrssInitSchemaErrors(t *testing.T) {
	p := &Plugin{}

	// Closed DB → the schema exec fails.
	if err := p.InitSchema(covrssClosedDB(t)); err == nil {
		t.Error("closed DB: expected an error")
	}

	// A table squatting on an index name → CREATE INDEX fails.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE idx_ct_rss_items_feed (x INTEGER)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := p.InitSchema(bare); err == nil {
		t.Error("index name collision: expected an error")
	}
}

// TestCovrssEnsureColumnsErrors covers the schema-upgrade helpers' error
// branches directly: closed databases fail the PRAGMA checks, and views
// squatting on table names fail the ALTERs.
func TestCovrssEnsureColumnsErrors(t *testing.T) {
	// Closed DBs fail the PRAGMA table_info queries.
	if err := ensureItemColumns(covrssClosedDB(t)); err == nil ||
		!strings.Contains(err.Error(), "schema check") {
		t.Errorf("ensureItemColumns(closed) err = %v, want a schema-check error", err)
	}
	if err := ensureConfigColumns(covrssClosedDB(t)); err == nil ||
		!strings.Contains(err.Error(), "config schema check") {
		t.Errorf("ensureConfigColumns(closed) err = %v, want a config-schema-check error", err)
	}

	// A view named ct_rss_items: the PRAGMA lists its columns, the missing
	// column ALTER fails because views cannot be altered.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE VIEW ct_rss_items AS SELECT 1 AS id`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := ensureItemColumns(bare); err == nil ||
		!strings.Contains(err.Error(), "add column") {
		t.Errorf("ensureItemColumns(view) err = %v, want an add-column error", err)
	}

	// Same trick for the config table (missing use_batch column).
	bare2 := covrssBareDB(t)
	if _, err := bare2.Exec(`CREATE VIEW ct_rss_config AS SELECT 1 AS note_id`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := ensureConfigColumns(bare2); err == nil ||
		!strings.Contains(err.Error(), "add config column") {
		t.Errorf("ensureConfigColumns(view) err = %v, want an add-config-column error", err)
	}
}

// TestCovrssEnsureColumnsIdempotent pins the upgrade helpers' happy path:
// running them against the current schema is a no-op, and a legacy
// items table gains exactly the missing columns.
func TestCovrssEnsureColumnsIdempotent(t *testing.T) {
	p, d, _ := covrssNewReader(t, "")
	if err := ensureItemColumns(d.DB); err != nil {
		t.Errorf("ensureItemColumns(current): %v", err)
	}
	if err := ensureConfigColumns(d.DB); err != nil {
		t.Errorf("ensureConfigColumns(current): %v", err)
	}

	// Legacy items table with only the pre-evaluation columns.
	bare := covrssBareDB(t)
	if _, err := bare.Exec(`CREATE TABLE ct_rss_items (id INTEGER PRIMARY KEY, feed_id INTEGER, title TEXT)`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := ensureItemColumns(bare); err != nil {
		t.Fatalf("ensureItemColumns(legacy): %v", err)
	}
	var n int
	if err := bare.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ct_rss_items') WHERE name = 'significance'`).Scan(&n); err != nil {
		t.Fatalf("check column: %v", err)
	}
	if n != 1 {
		t.Error("significance column was not added to the legacy table")
	}
	// Second run is a no-op (idempotent).
	if err := ensureItemColumns(bare); err != nil {
		t.Errorf("ensureItemColumns(second run): %v", err)
	}
	_ = p
}

// TestCovrssDefaultScoringFormulaCompiled pins that the default scoring
// always carries a compiled formula (the defensive nil-formula fallback in
// computePoints stays unreachable by construction).
func TestCovrssDefaultScoringFormulaCompiled(t *testing.T) {
	s := defaultScoring()
	if s.Formula == nil {
		t.Fatal("default scoring must carry a compiled formula")
	}
	// computePoints through the formula path matches the legacy arithmetic.
	m := evalMetrics{Significance: 0.7, Negativity: 0.2, Relevance: 0.6, NowDirect: 3.2, FutureIndirect: 2000}
	if got, want := computePoints(m, s, 1.5, 1.0), computePointsLegacy(m, s.Weights, 1.5); got != want {
		t.Errorf("computePoints = %v, legacy = %v; want identical", got, want)
	}
}

// TestCovrssManifestActionsDeclared pins the manifest/handler contract:
// every declared action id dispatches (unknown ids are rejected), so the
// server never routes to a missing handler.
func TestCovrssManifestActionsDeclared(t *testing.T) {
	p := &Plugin{}
	m := p.Manifest()
	if len(m.Actions) == 0 {
		t.Fatal("manifest declares no actions")
	}
	_, d, noteID := covrssNewReader(t, `{"feeds":[]}`)
	for _, a := range m.Actions {
		// Dispatch with empty params: validation errors are fine,
		// ErrUnknownAction is not.
		_, err := p.HandleAction(context.Background(), d.DB, 0, noteID, a.ID, jsonRaw(`{}`))
		if err == notetype.ErrUnknownAction {
			t.Errorf("action %q declared in the manifest but not dispatched", a.ID)
		}
	}
}
