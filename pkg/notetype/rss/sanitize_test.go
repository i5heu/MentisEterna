package rss

import (
	"context"
	"strings"
	"testing"
)

// Feed item URLs are UNTRUSTED: whoever publishes a feed — or anyone who can
// tamper with a plain-http feed in transit — controls every <link> element.
// The reader binds item URLs to <a :href> (Vue sets attributes verbatim), so
// a javascript: link would be stored XSS waiting for one click. These tests
// pin the boundary at every layer: parse keeps the raw value (parsing must
// not judge), prepareItem is where the guard applies, the view and actions
// re-bound legacy rows, and the UI has its own safeHref (url.js) on top.

func TestSafeURLProperties(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"https url kept", "https://example.com/article", "https://example.com/article"},
		{"http url kept", "http://example.com/a?b=1", "http://example.com/a?b=1"},
		{"uppercase scheme kept", "HTTPS://Example.Com/@a", "HTTPS://Example.Com/@a"},
		{"query and fragment kept", "https://example.com/x?y=1#z", "https://example.com/x?y=1#z"},
		{"surrounding space trimmed", "  https://example.com/@a  ", "https://example.com/@a"},
		{"javascript url dropped", "javascript:alert(document.cookie)", ""},
		{"js url with whitespace dropped", " javascript:alert(1)", ""},
		{"data url dropped", "data:text/html,<script>alert(1)</script>", ""},
		{"vbscript url dropped", "vbscript:msgbox(1)", ""},
		{"file url dropped", "file:///etc/passwd", ""},
		{"protocol-relative dropped", "//evil.example/a", ""},
		{"relative path dropped", "/article", ""},
		{"bare host dropped", "example.com", ""},
		{"embedded control char dropped", "https://evil.example/\u0000javascript:alert(1)", ""},
		{"newline in url dropped", "https://evil.example/x\njavascript:alert(1)", ""},
		{"no host dropped", "https://", ""},
		{"oversize dropped", "https://example.org/" + strings.Repeat("a", 4000), ""},
		{"empty dropped", "", ""},
		{"whitespace-only dropped", "   ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeURL(tc.in); got != tc.want {
				t.Fatalf("safeURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestPrepareItemDropsExecutableLinks drives the full parse→prepare path of
// a hostile feed: only absolute http(s) links may be stored (and fetched).
func TestPrepareItemDropsExecutableLinks(t *testing.T) {
	feedXML := `<?xml version="1.0"?>
<rss version="2.0"><channel><title>Hostile Feed</title>
<item><title>Fine headline</title>
<link>javascript:fetch('/api/notes',{method:'POST'})</link>
<guid>evil-1</guid><description>short snippet</description></item>
<item><title>Also fine</title>
<link>https://example.com/good-article</link>
<guid>good-1</guid><description>short snippet</description></item>
</channel></rss>`

	doc, err := ParseFeed([]byte(feedXML))
	if err != nil {
		t.Fatalf("ParseFeed: %v", err)
	}
	if len(doc.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(doc.Items))
	}
	// The parser keeps the raw link — the dedup key hashes it — but
	// prepareItem must refuse anything non-http(s).
	if doc.Items[0].Link == "" {
		t.Fatalf("ParseFeed must keep the raw link for ItemKey stability")
	}

	p, fetched := prepareItem(context.Background(), doc.Items[0], defaultConfig())
	if p.Link != "" {
		t.Fatalf("javascript: link must be dropped, got %q", p.Link)
	}
	if fetched != 0 {
		t.Fatalf("a dropped link must not be fetched, got fetched=%d", fetched)
	}
	if p.FullStatus != "none" {
		t.Fatalf("full_status = %q, want none (no fetch attempted)", p.FullStatus)
	}

	g, _ := prepareItem(context.Background(), doc.Items[1], defaultConfig())
	if g.Link != "https://example.com/good-article" {
		t.Fatalf("https link must survive, got %q", g.Link)
	}
}

// TestInsertFeedItemsStoresSanitizedLinks pins the persist boundary: the
// row in ct_rss_items never carries an executable URL.
func TestInsertFeedItemsStoresSanitizedLinks(t *testing.T) {
	_, d, _, feedID, _ := readerFixture(t, "unrelated content")

	oc := feedOutcome{feed: feedRow{ID: feedID, URL: "https://a.example/rss"}}
	oc.items = []preparedItem{
		{Key: "evil-key", Title: "Evil", Link: "javascript:alert(1)", FeedContent: "x", FullStatus: "none"},
		{Key: "good-key", Title: "Good", Link: "https://example.com/good", FeedContent: "x", FullStatus: "none"},
	}
	if _, _, err := insertFeedItems(d.DB, oc, defaultConfig(), parseRules("")); err != nil {
		t.Fatalf("insertFeedItems: %v", err)
	}

	var evilURL, goodURL string
	if err := d.QueryRow(`SELECT url FROM ct_rss_items WHERE item_key = 'evil-key'`).Scan(&evilURL); err != nil {
		t.Fatalf("load evil row: %v", err)
	}
	if err := d.QueryRow(`SELECT url FROM ct_rss_items WHERE item_key = 'good-key'`).Scan(&goodURL); err != nil {
		t.Fatalf("load good row: %v", err)
	}
	if evilURL != "" {
		t.Fatalf("executable URL must never be stored, got %q", evilURL)
	}
	if goodURL != "https://example.com/good" {
		t.Fatalf("https URL must be stored verbatim, got %q", goodURL)
	}

}

// TestViewAndActionsDropLegacyScriptURLs simulates rows persisted before the
// guard existed and pins every read boundary: the view, get_item, and
// save_as_note must never surface a non-http(s) URL.
func TestViewAndActionsDropLegacyScriptURLs(t *testing.T) {
	p, d, noteID, feedID, _ := readerFixture(t, "The full article body text.")

	// A "legacy" row carrying an executable URL straight in the table.
	res, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, url, author, fetched_at, feed_content, classify_status)
		 VALUES (?, 'legacy-evil', 'Legacy Evil', 'javascript:alert(document.domain)', '', ?, 'body text', 'done')`,
		feedID, nowStr(),
	)
	if err != nil {
		t.Fatalf("insert legacy item: %v", err)
	}
	legacyID, _ := res.LastInsertId()

	// 1. The view.
	v, err := p.BuildView(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view, ok := v.(*View)
	if !ok {
		t.Fatalf("view type: %T", v)
	}
	for _, it := range view.Items {
		if it.ID == legacyID && it.URL != "" {
			t.Fatalf("view must drop the legacy executable URL, got %q", it.URL)
		}
	}

	// 2. get_item.
	got, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "get_item",
		[]byte(`{"item_id":`+itoa(legacyID)+`}`))
	if err != nil {
		t.Fatalf("get_item: %v", err)
	}
	detail, ok := got.(*ArticleDetail)
	if !ok {
		t.Fatalf("get_item type: %T", got)
	}
	if detail.URL != "" {
		t.Fatalf("get_item must drop the legacy executable URL, got %q", detail.URL)
	}

	// 3. save_as_note: the markdown body must not embed the link either.
	saved, err := p.HandleAction(context.Background(), d.DB, 0, noteID, "save_as_note",
		[]byte(`{"item_id":`+itoa(legacyID)+`}`))
	if err != nil {
		t.Fatalf("save_as_note: %v", err)
	}
	m, ok := saved.(map[string]any)
	if !ok {
		t.Fatalf("save_as_note type: %#v", saved)
	}
	newNoteID, _ := m["note_id"].(int64)
	var body string
	if err := d.QueryRow(`SELECT body FROM updates WHERE note_id = ?`, newNoteID).Scan(&body); err != nil {
		t.Fatalf("load saved body: %v", err)
	}
	if strings.Contains(body, "javascript:") {
		t.Fatalf("saved note body must not carry the executable URL: %q", body)
	}
	if strings.Contains(body, "[Open original]") {
		t.Fatalf("a dropped link must not render an empty markdown link: %q", body)
	}
}

// TestLoadPendingItemsDropsLegacyScriptURLs pins the drain read boundary: a
// legacy hostile URL never reaches the LLM prompt.
func TestLoadPendingItemsDropsLegacyScriptURLs(t *testing.T) {
	_, d, noteID, feedID, _ := readerFixture(t, "article body")

	if _, err := d.Exec(
		`INSERT INTO ct_rss_items (feed_id, item_key, title, url, author, fetched_at, feed_content, classify_status)
		 VALUES (?, 'legacy-evil2', 'Legacy Evil', 'javascript:alert(1)', '', ?, 'body text', 'pending')`,
		feedID, nowStr(),
	); err != nil {
		t.Fatalf("insert legacy item: %v", err)
	}

	items, err := loadPendingItems(d.DB, noteID)
	if err != nil {
		t.Fatalf("loadPendingItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 pending item, got %d", len(items))
	}
	if items[0].URL != "" {
		t.Fatalf("pending item URL must be dropped, got %q", items[0].URL)
	}
}
