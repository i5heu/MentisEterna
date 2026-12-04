package mastodon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Mastodon API's data is untrusted: a hostile instance — or, through
// federation, any remote fediverse server that mentions/follows the user —
// controls notification URLs, avatars, and names. These tests pin the
// boundary: nothing non-http(s) may be persisted or returned.

func TestSafeURLProperties(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"https url kept", "https://mastodon.social/@alice", "https://mastodon.social/@alice"},
		{"http url kept", "http://instance.example/@bob/7", "http://instance.example/@bob/7"},
		{"uppercase scheme kept", "HTTPS://Instance.Example/@a", "HTTPS://Instance.Example/@a"},
		{"query and fragment kept", "https://instance.example/x?y=1#z", "https://instance.example/x?y=1#z"},
		{"surrounding space trimmed", "  https://instance.example/@a  ", "https://instance.example/@a"},
		{"javascript url dropped", "javascript:alert(document.cookie)", ""},
		{"js url with whitespace dropped", " javascript:alert(1)", ""},
		{"data url dropped", "data:text/html,<script>alert(1)</script>", ""},
		{"vbscript url dropped", "vbscript:msgbox(1)", ""},
		{"file url dropped", "file:///etc/passwd", ""},
		{"protocol-relative dropped", "//evil.example/@alice", ""},
		{"relative path dropped", "/@alice", ""},
		{"bare host dropped", "instance.example", ""},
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

func TestSanitizeAccountBoundsUntrustedFields(t *testing.T) {
	acct := sanitizeAccount(Account{
		ID:          strings.Repeat("i", 900),
		Username:    "mallory",
		Acct:        "mallory@evil.example",
		DisplayName: strings.Repeat("X", 900),
		URL:         "javascript:alert(1)",
		Avatar:      "data:image/svg+xml,<svg onload=alert(1)>",
	})
	if acct.URL != "" || acct.Avatar != "" {
		t.Fatalf("script URLs must be dropped, got %+v", acct)
	}
	if n := len([]rune(acct.DisplayName)); n > maxNameLength+1 {
		t.Fatalf("display name not capped: %d runes", n)
	}
	if len([]rune(acct.ID)) > maxNameLength+1 {
		t.Fatalf("id not capped: %d runes", len([]rune(acct.ID)))
	}
	if acct.Acct != "mallory@evil.example" || acct.Username != "mallory" {
		t.Fatalf("short fields must survive untouched: %+v", acct)
	}
}

func TestFlattenNotificationDropsScriptURLs(t *testing.T) {
	n := flattenNotification(rawNotification{
		ID:        "n-evil",
		Type:      "mention",
		CreatedAt: "2026-01-02T03:04:05.000Z",
		Account: Account{
			Acct:        "mallory@evil.example",
			DisplayName: "Mallory \u202e<svg onload=alert(1)>",
			URL:         "javascript:alert(document.domain)",
			Avatar:      "data:image/svg+xml,<svg onload=alert(1)>",
		},
		Status: &Status{
			ID:  "s-evil",
			URL: "javascript:alert(1)",
			// htmlToText strips the markup; the remaining text must be
			// plain and capped.
			Content: "<p>" + strings.Repeat("lorem ", 1000) + "</p>",
		},
	}, "2026-01-02T03:05:00.000Z")

	if n.AccountURL != "" || n.StatusURL != "" || n.AvatarURL != "" {
		t.Fatalf("non-http(s) URLs must be dropped, got %+v", n)
	}
	// display_name is a TEXT field (Mastodon sends it unrendered): literal
	// markup characters are inert because the UI only ever renders them as
	// escaped text — the row just must not carry executable URLs and must
	// be capped.
	if got := len([]rune(n.DisplayName)); got > maxNameLength+1 {
		t.Fatalf("display name not capped: %d runes", got)
	}
	if !strings.Contains(n.DisplayName, "Mallory") {
		t.Fatalf("display name mangled: %q", n.DisplayName)
	}
	if got := len([]rune(n.StatusText)); got > maxStatusTextLength+1 {
		t.Fatalf("status text not capped: %d runes", got)
	}
	if strings.Contains(n.StatusText, "<p>") {
		t.Fatalf("status text still contains markup: %q", n.StatusText)
	}
}

// TestSyncNotificationsSanitizesStoredRows drives the full refresh path
// against a hostile instance payload and asserts nothing executable ever
// lands in ct_mastodon_notifications.
func TestSyncNotificationsSanitizesStoredRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[
			{"id":"ne1","type":"mention","created_at":"2026-01-02T03:04:05.000Z",
			 "account":{"id":"9","username":"mallory","acct":"mallory@evil.example",
				"display_name":"Mallory","url":"javascript:alert(document.cookie)",
				"avatar":"data:image/svg+xml,<svg onload=alert(1)>"},
			 "status":{"id":"se1","url":"vbscript:msgbox","visibility":"public",
				"created_at":"2026-01-02T03:04:05.000Z",
				"content":"<p>hi <b>there</b> &amp; welcome</p>"}}
		]`)
	}))
	t.Cleanup(srv.Close)

	d := newTestDB(t)
	noteID := createNote(t, d, "Masto")
	saveConfig(t, d, noteID, fmt.Sprintf(`{"instance":%q,"poll_minutes":15}`, srv.URL))
	setStoredToken(t, d, noteID, "tok-1")
	p := &Plugin{}

	if _, err := p.HandleAction(context.Background(), d, 0, noteID, "refresh_notifications", nil); err != nil {
		t.Fatalf("refresh_notifications: %v", err)
	}

	var rows []struct {
		AccountURL string
		StatusURL  string
		AvatarURL  string
		StatusText string
	}
	rs, err := d.Query(`SELECT account_url, status_url, avatar_url, status_text
		FROM ct_mastodon_notifications WHERE note_id = ?`, noteID)
	if err != nil {
		t.Fatalf("query notifications: %v", err)
	}
	defer func() { _ = rs.Close() }()
	for rs.Next() {
		var r struct {
			AccountURL string
			StatusURL  string
			AvatarURL  string
			StatusText string
		}
		if err := rs.Scan(&r.AccountURL, &r.StatusURL, &r.AvatarURL, &r.StatusText); err != nil {
			t.Fatalf("scan: %v", err)
		}
		rows = append(rows, r)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 stored notification, got %d", len(rows))
	}
	r := rows[0]
	if r.AccountURL != "" || r.StatusURL != "" || r.AvatarURL != "" {
		t.Fatalf("executable URLs must never be stored: %+v", r)
	}
	if r.StatusText != "hi there & welcome" {
		t.Fatalf("flattened text mismatch: %q", r.StatusText)
	}
}

// TestPostStatusResultBoundsUntrustedFields pins the post response: the
// instance-supplied status URL survives only as http(s).
func TestPostStatusResultBoundsUntrustedFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"42","url":"javascript:alert(1)",
			"content":"<p>hello <b>world</b></p>","visibility":"public",
			"created_at":"2026-06-01T12:00:00.000Z"}`)
	}))
	t.Cleanup(srv.Close)

	res, err := postStatus(context.Background(), srv.URL, "tok-1", "hi", "public")
	if err != nil {
		t.Fatalf("postStatus: %v", err)
	}
	if res.URL != "" {
		t.Fatalf("javascript: URL must be dropped from the post result, got %q", res.URL)
	}
	if res.Text != "hello world" {
		t.Fatalf("flattened text mismatch: %q", res.Text)
	}
}
