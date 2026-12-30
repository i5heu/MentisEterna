package rss

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// feedXMLWithItems builds a minimal RSS document with one item per GUID.
// Content length controls whether prepareItem would fetch full content.
func feedXMLWithItems(feedURL string, guids []string, contentRunes int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<rss version="2.0"><channel><title>Dedup Feed</title>` + "\n")
	for _, g := range guids {
		fmt.Fprintf(&b, "<item><title>%s</title><link>%s/article-%s</link><guid>%s</guid><description>%s</description></item>\n",
			g, feedURL, g, g, strings.Repeat("x", contentRunes))
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

func TestFetchFeedOutcomeSkipsKnownItemsBeforeFullFetch(t *testing.T) {
	withPrivateHosts(t)
	var articleHits atomic.Int32
	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/article-") {
			articleHits.Add(1)
			_, _ = w.Write([]byte("<html><body><article><p>" + strings.Repeat("fetched paragraph ", 60) + "</p></article></body></html>"))
			return
		}
		_, _ = w.Write([]byte(feedXMLWithItems(srvURL, []string{"g1", "g2"}, 10)))
	})
	srvURL = srv.URL

	cfg := Config{FetchFullContent: true}
	// g1 is already stored: it must be skipped BEFORE its article is fetched.
	oc := fetchFeedOutcome(context.Background(), feedRow{ID: 1, URL: srv.URL + "/feed"}, cfg, true, map[string]bool{"g1": true})
	if oc.errStr != "" {
		t.Fatalf("fetchFeedOutcome: %s", oc.errStr)
	}
	if len(oc.items) != 1 || oc.items[0].Key != "g2" {
		t.Errorf("prepared items = %+v, want only g2", oc.items)
	}
	if n := articleHits.Load(); n != 1 {
		t.Errorf("article fetches = %d, want exactly 1 (the known item must not be fetched)", n)
	}
}

func TestFetchFeedOutcomeSkipsInBatchDuplicateKeys(t *testing.T) {
	withPrivateHosts(t)
	var articleHits atomic.Int32
	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/article-") {
			articleHits.Add(1)
			_, _ = w.Write([]byte("<html><body><article><p>" + strings.Repeat("fetched paragraph ", 60) + "</p></article></body></html>"))
			return
		}
		// Two items sharing one GUID: the second is an in-document duplicate.
		_, _ = w.Write([]byte(feedXMLWithItems(srvURL, []string{"g1", "g1"}, 10)))
	})
	srvURL = srv.URL

	oc := fetchFeedOutcome(context.Background(), feedRow{ID: 1, URL: srv.URL + "/feed"}, Config{FetchFullContent: true}, true, nil)
	if oc.errStr != "" {
		t.Fatalf("fetchFeedOutcome: %s", oc.errStr)
	}
	if len(oc.items) != 1 {
		t.Errorf("prepared items = %d, want 1 (in-document duplicate skipped)", len(oc.items))
	}
	if n := articleHits.Load(); n != 1 {
		t.Errorf("article fetches = %d, want 1", n)
	}
}

func TestFetchFeedOutcomeCapsParsedItems(t *testing.T) {
	withPrivateHosts(t)
	oldCap := maxItemsPerFeedPerRefresh
	maxItemsPerFeedPerRefresh = 3
	defer func() { maxItemsPerFeedPerRefresh = oldCap }()

	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(feedXMLWithItems(srvURL, []string{"a", "b", "c", "d", "e"}, fullContentMinRunes+10)))
	})
	srvURL = srv.URL

	oc := fetchFeedOutcome(context.Background(), feedRow{ID: 1, URL: srv.URL + "/feed"}, Config{FetchFullContent: false}, true, nil)
	if oc.errStr != "" {
		t.Fatalf("fetchFeedOutcome: %s", oc.errStr)
	}
	if len(oc.items) != 3 {
		t.Errorf("prepared items = %d, want the cap of 3", len(oc.items))
	}
}

func TestFetchFeedOutcomeCapsOutcomeBytes(t *testing.T) {
	withPrivateHosts(t)
	oldCap := maxFeedOutcomeBytes
	maxFeedOutcomeBytes = 1000
	defer func() { maxFeedOutcomeBytes = oldCap }()

	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Each item contributes ~600 bytes of prepared feed content.
		_, _ = w.Write([]byte(feedXMLWithItems(srvURL, []string{"a", "b", "c", "d"}, 600)))
	})
	srvURL = srv.URL

	oc := fetchFeedOutcome(context.Background(), feedRow{ID: 1, URL: srv.URL + "/feed"}, Config{FetchFullContent: false}, true, nil)
	if oc.errStr != "" {
		t.Fatalf("fetchFeedOutcome: %s", oc.errStr)
	}
	// 600 + 600 > 1000: processing stops after the second item (one-item
	// overshoot is by design).
	if len(oc.items) != 2 {
		t.Errorf("prepared items = %d, want 2 before the byte cap stops the loop", len(oc.items))
	}
}

func TestRefreshNoteSkipsStoredItemsOnSecondRefresh(t *testing.T) {
	withPrivateHosts(t)
	var articleHits atomic.Int32
	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/article-") {
			articleHits.Add(1)
			_, _ = w.Write([]byte("<html><body><article><p>" + strings.Repeat("fetched paragraph ", 60) + "</p></article></body></html>"))
			return
		}
		_, _ = w.Write([]byte(feedXMLWithItems(srvURL, []string{"g1", "g2"}, 10)))
	})
	srvURL = srv.URL

	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"`+srv.URL+`/feed","name":"F","enabled":true}],"auto_classify":false,"fetch_full_content":true}`)
	_ = p
	setNoteBody(t, d, noteID, "")

	if _, err := refreshNote(d.DB, noteID, true); err != nil {
		t.Fatalf("first refreshNote: %v", err)
	}
	first := articleHits.Load()
	if first != 2 {
		t.Fatalf("first refresh article fetches = %d, want 2", first)
	}
	var stored int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_rss_items`).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("stored items = %d, %v; want 2", stored, err)
	}

	// Second refresh of the same document: every item is already stored, so
	// no article may be fetched again and nothing new is inserted.
	summary, err := refreshNote(d.DB, noteID, true)
	if err != nil {
		t.Fatalf("second refreshNote: %v", err)
	}
	if n := articleHits.Load(); n != first {
		t.Errorf("second refresh fetched %d additional article(s); stored items must be skipped pre-fetch", n-first)
	}
	if !strings.Contains(summary, "+0 new") {
		t.Errorf("second refresh summary = %q, want +0 new", summary)
	}
}

func TestFeedNameCappedAtEveryBoundary(t *testing.T) {
	withPrivateHosts(t)
	longName := strings.Repeat("n", 500)

	// Save path: a user-typed over-long feed name is clipped on normalize.
	p, d, noteID := covrssNewReader(t, `{"feeds":[{"url":"https://a.example/rss","name":"`+longName+`","enabled":true}]}`)
	_ = p
	var stored string
	if err := d.QueryRow(`SELECT name FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(stored)); got != maxFeedNameRunes {
		t.Errorf("stored feed name = %d runes, want the cap %d", got, maxFeedNameRunes)
	}

	// Load path: a legacy over-long row is clipped on read.
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET name = ? WHERE note_id = ?`, longName, noteID); err != nil {
		t.Fatal(err)
	}
	loaded, err := p.LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(loaded), strings.Repeat("n", maxFeedNameRunes)) || strings.Contains(string(loaded), longName) {
		t.Errorf("LoadConfig did not clip the legacy feed name")
	}

	// Auto-fill path: an over-long feed TITLE is clipped before storage.
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>` + longName + `</title></channel></rss>`))
	})
	if _, err := d.Exec(`UPDATE ct_rss_feeds SET url = ?, name = '' WHERE note_id = ?`, srv.URL+"/feed", noteID); err != nil {
		t.Fatal(err)
	}
	if _, err := refreshNote(d.DB, noteID, true); err != nil {
		t.Fatalf("refreshNote: %v", err)
	}
	if err := d.QueryRow(`SELECT name FROM ct_rss_feeds WHERE note_id = ?`, noteID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(stored)); got != maxFeedNameRunes {
		t.Errorf("auto-filled feed name = %d runes, want the cap %d", got, maxFeedNameRunes)
	}
}
