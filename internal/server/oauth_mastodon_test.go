package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/pkg/notetype/mastodon"
)

// mastodonOAuthFixture inserts a mastodon-typed note and a pending OAuth
// state row for it, returning the note id and state.
func mastodonOAuthFixture(t *testing.T, s *Server) (noteID int64, state string) {
	t.Helper()
	if err := (&mastodon.Plugin{}).InitSchema(s.db.DB); err != nil {
		t.Fatalf("mastodon schema: %v", err)
	}
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Masto', 'mastodon')`)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	noteID, err = res.LastInsertId()
	if err != nil {
		t.Fatalf("note id: %v", err)
	}
	state = "state-test"
	_, err = s.db.Exec(`
		INSERT INTO ct_mastodon_oauth (note_id, instance, client_id, client_secret, redirect_uri, state, created_at)
		VALUES (?, 'https://mastodon.invalid', 'cid', 'csec', 'https://app.example.org/oauth/mastodon/callback', ?, ?)`,
		noteID, state, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		t.Fatalf("insert oauth row: %v", err)
	}
	return noteID, state
}

func TestMastodonOAuthCallbackRequiresAuth(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=x&state=y", nil)
	w := httptest.NewRecorder()
	s.requireAuth(http.HandlerFunc(s.handleMastodonOAuthCallback)).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated callback: expected 401, got %d", w.Code)
	}
}

func TestMastodonOAuthCallbackUnknownState(t *testing.T) {
	s := newTestServer(t)
	if err := (&mastodon.Plugin{}).InitSchema(s.db.DB); err != nil {
		t.Fatalf("mastodon schema: %v", err)
	}
	token := createTestSession(t, s)

	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=x&state=nope", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown state: expected 400, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "unknown or expired") {
		t.Fatalf("error page must explain the failure, got: %s", body)
	}
	if !strings.Contains(body, `href="/"`) {
		t.Fatalf("error page must link back to the app root, got: %s", body)
	}
}

func TestMastodonOAuthCallbackInstanceRefused(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)

	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?error=access_denied", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("refused login: expected 400, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "access_denied") {
		t.Fatalf("error page must surface the instance's refusal, got: %s", w.Body.String())
	}
}

func TestMastodonOAuthCallbackFailedExchangeKeepsNoteLink(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	noteID, state := mastodonOAuthFixture(t, s)

	// The fixture's instance is unreachable (the SSRF guard refuses its
	// loopback sibling instantly), so the code exchange fails — but the
	// state matched a note, so the error page must link back to it.
	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=x&state="+state, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("failed exchange: expected 400, got %d", w.Code)
	}
	body := w.Body.String()
	if want := "/note/" + strconv.FormatInt(noteID, 10); !strings.Contains(body, `href="`+want+`"`) {
		t.Fatalf("error page must link back to note %d, got: %s", noteID, body)
	}
}

func TestMastodonOAuthCallbackWrongMethod(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)

	r := httptest.NewRequest(http.MethodPost, "/oauth/mastodon/callback", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleMastodonOAuthCallback(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST callback: expected 405, got %d", w.Code)
	}
}

// TestMastodonOAuthCallbackNotStored pins the cache policy: the callback URL
// carries the authorization code in its query and its pages identify the
// connected account — neither response may be cached by anyone.
func TestMastodonOAuthCallbackNotStored(t *testing.T) {
	s := newTestServer(t)
	h := s.withSecurityHeaders(http.HandlerFunc(s.handleMastodonOAuthCallback))

	r := httptest.NewRequest(http.MethodGet, "/oauth/mastodon/callback?code=x&state=nope", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected no-store cache control on the OAuth callback, got %q", got)
	}
}

func TestMastodonOAuthDonePage(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	s.serveOAuthDonePage(w, 42, mastodon.Account{
		Acct:        "tester@masto.example",
		DisplayName: "Tester",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("done page: expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"Logged in as @tester@masto.example",
		"close this tab",
		`href="/note/42"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("done page must contain %q, got: %s", want, body)
		}
	}
	// The account is user-influenced text: it must be HTML-escaped.
	w2 := httptest.NewRecorder()
	s.serveOAuthDonePage(w2, 7, mastodon.Account{Acct: `<script>alert(1)</script>`})
	if strings.Contains(w2.Body.String(), "<script>") {
		t.Fatalf("done page must escape the account, got: %s", w2.Body.String())
	}
}
