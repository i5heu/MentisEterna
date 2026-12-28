package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"
)

func webClipTestPayload(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal web clip payload: %v", err)
	}
	return string(body)
}

func performWebClipRequest(s *Server, method, body, authToken string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/ingest/web", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	w := httptest.NewRecorder()
	s.handleWebIngest(w, req)
	return w
}

func webClipTestNoteCount(t *testing.T, s *Server) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	return count
}

func createWebClipTestParent(t *testing.T, s *Server) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('Clip parent', 'standard')`)
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("parent id: %v", err)
	}
	return id
}

func TestHandleWebIngestRejectsUnauthorizedAndMalformedRequests(t *testing.T) {
	validBody := webClipTestPayload(t, map[string]any{
		"title": "Example", "url": "https://example.com", "content": "text",
	})
	cases := map[string]struct {
		configuredToken string
		authToken       string
		method          string
		body            string
		wantStatus      int
	}{
		// An unset server token must disable the endpoint instead of allowing unauthenticated note creation.
		"ingest not configured": {configuredToken: "", authToken: "secret", method: http.MethodPost, body: validBody, wantStatus: http.StatusServiceUnavailable},
		// A missing bearer token must not reach note creation.
		"missing bearer token": {configuredToken: "secret", authToken: "", method: http.MethodPost, body: validBody, wantStatus: http.StatusUnauthorized},
		// A wrong bearer token must not reach note creation.
		"wrong bearer token": {configuredToken: "secret", authToken: "wrong", method: http.MethodPost, body: validBody, wantStatus: http.StatusUnauthorized},
		// The route is POST-only even when authentication succeeds.
		"wrong method": {configuredToken: "secret", authToken: "secret", method: http.MethodGet, body: validBody, wantStatus: http.StatusMethodNotAllowed},
		// Malformed JSON must be rejected before any database side effect.
		"malformed JSON": {configuredToken: "secret", authToken: "secret", method: http.MethodPost, body: `{not-json`, wantStatus: http.StatusBadRequest},
		// A second JSON value must be rejected rather than silently ignored.
		"trailing JSON value": {configuredToken: "secret", authToken: "secret", method: http.MethodPost, body: `{} {}`, wantStatus: http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			s.ingestToken = tc.configuredToken
			w := performWebClipRequest(s, tc.method, tc.body, tc.authToken)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if got := webClipTestNoteCount(t, s); got != 0 {
				t.Fatalf("notes created = %d, want 0", got)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestHandleWebIngestRejectsOversizedJSON(t *testing.T) {
	s := newTestServer(t)
	s.ingestToken = "secret"
	s.cfg.MaxJSONBodyBytes = 64
	body := webClipTestPayload(t, map[string]any{
		"title": "Example", "url": "https://example.com", "content": strings.Repeat("x", 128),
	})

	// The configured JSON cap must return 413 and leave no partial note behind.
	w := performWebClipRequest(s, http.MethodPost, body, "secret")
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", w.Code, w.Body.String())
	}
	if got := webClipTestNoteCount(t, s); got != 0 {
		t.Fatalf("notes created = %d, want 0", got)
	}
}

func TestHandleWebIngestValidatesInputBeforeCreatingNotes(t *testing.T) {
	cases := map[string]struct {
		payload map[string]any
	}{
		// Provenance is required; a note without its source URL is not a web clip.
		"missing URL": {payload: map[string]any{"title": "x", "content": "text"}},
		// Active-content schemes must never become clickable markdown links.
		"javascript URL": {payload: map[string]any{"url": "javascript:alert(1)", "content": "text"}},
		// Data URLs are not web pages and must not be persisted as source links.
		"data URL": {payload: map[string]any{"url": "data:text/html,hello", "content": "text"}},
		// Source links must be absolute so the app never resolves them against its own origin.
		"relative URL": {payload: map[string]any{"url": "/relative", "content": "text"}},
		// A scheme without a host is not a usable source page.
		"missing host": {payload: map[string]any{"url": "https://", "content": "text"}},
		// Embedded basic-auth credentials must not be copied into the note database.
		"URL credentials": {payload: map[string]any{"url": "https://user:pass@example.com/", "content": "text"}},
		// Raw whitespace can break markdown destinations and must be percent-encoded by the client.
		"URL whitespace": {payload: map[string]any{"url": "https://example.com/a b", "content": "text"}},
		// Angle brackets would escape the pointy-bracket markdown destination.
		"URL angle brackets": {payload: map[string]any{"url": "https://example.com/<script>", "content": "text"}},
		// Invalid percent encoding must be rejected instead of storing a malformed provenance link.
		"invalid URL escape": {payload: map[string]any{"url": "https://example.com/%zz", "content": "text"}},
		// Oversized URLs are rejected at the same trust boundary as RSS item links.
		"oversized URL": {payload: map[string]any{"url": "https://example.com/" + strings.Repeat("a", maxWebClipURLLength), "content": "text"}},
		// Empty captures would create useless notes; URL-only capture is intentionally not part of this endpoint.
		"missing content": {payload: map[string]any{"url": "https://example.com", "title": "x"}},
		// Whitespace-only page extracts are treated as empty captures.
		"blank content": {payload: map[string]any{"url": "https://example.com", "content": " \r\n\t "}},
		// Parent zero is invalid and must not reach the foreign-key insert.
		"zero parent": {payload: map[string]any{"url": "https://example.com", "content": "text", "parent_id": 0}},
		// Negative parent IDs are invalid and must not reach the foreign-key insert.
		"negative parent": {payload: map[string]any{"url": "https://example.com", "content": "text", "parent_id": -4}},
		// A nonexistent parent gets a client error rather than a foreign-key-driven 500.
		"missing parent": {payload: map[string]any{"url": "https://example.com", "content": "text", "parent_id": 999999}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			s.ingestToken = "secret"
			w := performWebClipRequest(s, http.MethodPost, webClipTestPayload(t, tc.payload), "secret")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
			}
			if got := webClipTestNoteCount(t, s); got != 0 {
				t.Fatalf("notes created = %d, want 0", got)
			}
		})
	}
}

func TestHandleWebIngestCreatesStandardNoteWithProvenance(t *testing.T) {
	s := newTestServer(t)
	s.ingestToken = "secret"
	parentID := createWebClipTestParent(t, s)
	payload := webClipTestPayload(t, map[string]any{
		"title":     "  Example   Article  ",
		"url":       "HTTPS://example.com/article_(one)?x=1#part",
		"content":   "First line\r\n\r\nSecond line",
		"parent_id": parentID,
		"tags":      []string{"#Reading", " reading ", "Go"},
	})

	// A valid capture must reuse the standard-note pipeline, normalize metadata,
	// preserve its parent and source, and add the source tag exactly once.
	w := performWebClipRequest(s, http.MethodPost, payload, "secret")
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", w.Code, w.Body.String())
	}
	var got NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.ID <= 0 || got.Type != "standard" || got.Title != "Example Article" {
		t.Fatalf("unexpected note identity: %+v", got)
	}
	if got.ParentID == nil || *got.ParentID != parentID {
		t.Fatalf("parent_id = %v, want %d", got.ParentID, parentID)
	}
	if got.HighPrivate {
		t.Fatal("web clips must use the default non-private note state")
	}
	wantBody := "[Open original](<https://example.com/article_(one)?x=1#part>)\n\nFirst line\n\nSecond line"
	if diff := cmp.Diff(wantBody, got.Body); diff != "" {
		t.Fatalf("body mismatch (-want +got):\n%s", diff)
	}
	// loadTags returns names in lexical order; this also verifies # stripping,
	// case folding, deduplication, and the automatic web-clip classification.
	wantTags := []string{"go", "reading", "web-clip"}
	if diff := cmp.Diff(wantTags, got.Tags); diff != "" {
		t.Fatalf("tags mismatch (-want +got):\n%s", diff)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var storedBody string
	if err := s.db.QueryRow(`SELECT body FROM updates WHERE note_id = ?`, got.ID).Scan(&storedBody); err != nil {
		t.Fatalf("load stored body: %v", err)
	}
	if diff := cmp.Diff(got.Body, storedBody); diff != "" {
		t.Fatalf("stored body mismatch (-response +db):\n%s", diff)
	}
}

func TestHandleWebIngestDefaultsTitle(t *testing.T) {
	s := newTestServer(t)
	s.ingestToken = "secret"
	payload := webClipTestPayload(t, map[string]any{
		"title": " \t ", "url": "https://example.com", "content": "text",
	})

	// A blank page title gets an explicit fallback, avoiding an unexpected async
	// title-generation job and keeping the capture request synchronous.
	w := performWebClipRequest(s, http.MethodPost, payload, "secret")
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", w.Code, w.Body.String())
	}
	var got NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.Title != "Web clip" {
		t.Fatalf("title = %q, want Web clip", got.Title)
	}
	if diff := cmp.Diff([]string{"web-clip"}, got.Tags); diff != "" {
		t.Fatalf("tags mismatch (-want +got):\n%s", diff)
	}
}

func TestNormalizeWebClipURL(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw     string
		want    string
		wantErr bool
	}{
		// Surrounding whitespace is ignored while the canonical URL remains unchanged.
		"trim surrounding space": {raw: "  https://example.com/a  ", want: "https://example.com/a"},
		// URL schemes are case-insensitive and are canonicalized to lowercase.
		"uppercase scheme": {raw: "HTTPS://example.com/a", want: "https://example.com/a"},
		// Balanced parentheses, queries, and fragments are valid inside the angle-bracket markdown destination.
		"parentheses query fragment": {raw: "https://example.com/a_(b)?x=1#frag", want: "https://example.com/a_(b)?x=1#frag"},
		// Plain HTTP remains supported for self-hosted LAN installations.
		"plain HTTP": {raw: "http://192.168.1.20:8080/page", want: "http://192.168.1.20:8080/page"},
		// Empty input has no provenance and must fail.
		"empty": {raw: "", wantErr: true},
		// Non-http schemes are rejected even when they have a host-like suffix.
		"ftp scheme": {raw: "ftp://example.com/a", wantErr: true},
		// Credentials are sensitive and are never required to read the captured text.
		"userinfo": {raw: "https://user@example.com/a", wantErr: true},
		// Embedded newlines could inject additional markdown content.
		"newline": {raw: "https://example.com/a\nInjected", wantErr: true},
		// Raw angle brackets would terminate the markdown destination early.
		"angle bracket": {raw: "https://example.com/>", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizeWebClipURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeWebClipURL(%q) = %q, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeWebClipURL(%q): %v", tc.raw, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("URL mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNormalizeWebClipTitleBoundaries(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw  string
		want string
	}{
		// Empty titles receive a stable explicit fallback.
		"blank": {raw: " \n\t ", want: "Web clip"},
		// Page-title whitespace is collapsed so list rows remain readable.
		"collapse whitespace": {raw: "  A\n  title\t here ", want: "A title here"},
		// Exactly 300 runes must remain byte-for-byte unchanged.
		"exact rune limit": {raw: strings.Repeat("🙂", maxWebClipTitleLength), want: strings.Repeat("🙂", maxWebClipTitleLength)},
		// One rune over the limit is shortened to 300 runes with an ellipsis, never split UTF-8.
		"multibyte over limit": {raw: strings.Repeat("🙂", maxWebClipTitleLength+1), want: strings.Repeat("🙂", maxWebClipTitleLength-1) + "…"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := normalizeWebClipTitle(tc.raw)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("title mismatch (-want +got):\n%s", diff)
			}
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) > maxWebClipTitleLength {
				t.Fatalf("invalid or oversized title: valid=%t runes=%d", utf8.ValidString(got), utf8.RuneCountInString(got))
			}
		})
	}
}

func TestNormalizeWebClipContentBoundaries(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw           string
		want          string
		wantTruncated bool
	}{
		// CRLF and CR line endings are canonicalized before storage.
		"line endings": {raw: "a\r\nb\rc", want: "a\nb\nc"},
		// Surrounding whitespace does not create empty first or last paragraphs.
		"trim": {raw: " \n text \n ", want: "text"},
		// Whitespace-only captures remain empty so the handler can reject them.
		"blank": {raw: " \r\n\t", want: ""},
		// Exact-limit content is not marked truncated or given a notice.
		"exact rune limit": {raw: strings.Repeat("🙂", maxWebClipContentLength), want: strings.Repeat("🙂", maxWebClipContentLength)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, truncated := normalizeWebClipContent(tc.raw)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("content mismatch (-want +got):\n%s", diff)
			}
			if truncated != tc.wantTruncated {
				t.Fatalf("truncated = %t, want %t", truncated, tc.wantTruncated)
			}
		})
	}

	// Multibyte content over the limit must retain exactly the first 100k runes,
	// append a visible notice, and remain valid UTF-8.
	t.Run("multibyte truncation", func(t *testing.T) {
		t.Parallel()
		raw := strings.Repeat("🙂", maxWebClipContentLength+1)
		got, truncated := normalizeWebClipContent(raw)
		if !truncated {
			t.Fatal("truncated = false, want true")
		}
		if !utf8.ValidString(got) {
			t.Fatal("truncated content is not valid UTF-8")
		}
		prefix := strings.TrimSuffix(got, webClipTruncatedNotice)
		if prefix == got || utf8.RuneCountInString(prefix) != maxWebClipContentLength {
			t.Fatalf("truncated prefix runes = %d, want %d", utf8.RuneCountInString(prefix), maxWebClipContentLength)
		}
	})
}

// TestPropWebClipContentNormalization checks valid UTF-8, the rune cap, and
// idempotency; a byte-based cut or a second normalization changing the text
// would corrupt clipped notes or duplicate truncation notices.
func TestPropWebClipContentNormalization(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.String().Draw(rt, "raw")
		once, truncated := normalizeWebClipContent(raw)
		if !utf8.ValidString(once) {
			rt.Fatalf("invalid UTF-8 after normalization: %q", once)
		}
		if truncated {
			prefix := strings.TrimSuffix(once, webClipTruncatedNotice)
			if prefix == once || utf8.RuneCountInString(prefix) != maxWebClipContentLength {
				rt.Fatalf("invalid truncated prefix length %d", utf8.RuneCountInString(prefix))
			}
		} else if utf8.RuneCountInString(once) > maxWebClipContentLength {
			rt.Fatalf("untruncated content has %d runes", utf8.RuneCountInString(once))
		}
		twice, twiceTruncated := normalizeWebClipContent(once)
		if twice != once || twiceTruncated != truncated {
			rt.Fatalf("normalization is not idempotent: first=(%q,%t), second=(%q,%t)", once, truncated, twice, twiceTruncated)
		}
	})
}

// TestPropWebClipTitleNormalization checks the non-empty fallback, rune cap,
// valid UTF-8, and idempotency for arbitrary page-title input.
func TestPropWebClipTitleNormalization(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.String().Draw(rt, "raw")
		once := normalizeWebClipTitle(raw)
		if once == "" || !utf8.ValidString(once) || utf8.RuneCountInString(once) > maxWebClipTitleLength {
			rt.Fatalf("invalid normalized title %q", once)
		}
		if twice := normalizeWebClipTitle(once); twice != once {
			rt.Fatalf("title normalization is not idempotent: %q then %q", once, twice)
		}
	})
}

// TestPropWebClipURLAcceptedInvariant generates valid page URLs and verifies
// that every accepted result remains absolute http(s), credential-free, within
// the length cap, and stable when normalized again.
func TestPropWebClipURLAcceptedInvariant(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS"}).Draw(rt, "scheme")
		path := rapid.StringMatching(`[a-zA-Z0-9/_.()~-]{0,80}`).Draw(rt, "path")
		raw := scheme + "://example.com/" + path
		once, err := normalizeWebClipURL(raw)
		if err != nil {
			rt.Fatalf("valid URL rejected: %q: %v", raw, err)
		}
		u, err := url.Parse(once)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			rt.Fatalf("accepted URL lost its invariant: %q (%v)", once, err)
		}
		if utf8.RuneCountInString(once) > maxWebClipURLLength {
			rt.Fatalf("accepted URL exceeds cap: %d", utf8.RuneCountInString(once))
		}
		twice, err := normalizeWebClipURL(once)
		if err != nil || twice != once {
			rt.Fatalf("URL normalization is not idempotent: %q then %q (%v)", once, twice, err)
		}
	})
}

// TestPropWebClipURLNeverPanics supplies arbitrary untrusted strings; any
// accepted value must still satisfy the same http(s) and length invariants.
func TestPropWebClipURLNeverPanics(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.String().Draw(rt, "raw")
		normalized, err := normalizeWebClipURL(raw)
		if err != nil {
			return
		}
		u, parseErr := url.Parse(normalized)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			rt.Fatalf("unsafe URL accepted: %q", normalized)
		}
		if utf8.RuneCountInString(normalized) > maxWebClipURLLength {
			rt.Fatalf("oversized URL accepted: %d", utf8.RuneCountInString(normalized))
		}
	})
}

func TestHandleWebIngestContractFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/web_clip_contract.json")
	if err != nil {
		t.Fatalf("read contract fixture: %v", err)
	}
	var fixture struct {
		Limits struct {
			URL     int `json:"url"`
			Title   int `json:"title"`
			Content int `json:"content"`
		} `json:"limits"`
		Cases map[string]struct {
			Clip struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"clip"`
			Settings struct {
				ParentID *int64   `json:"parentId"`
				Tags     []string `json:"tags"`
			} `json:"settings"`
			Payload json.RawMessage `json:"payload"`
			Server  struct {
				Title string   `json:"title"`
				Body  string   `json:"body"`
				Tags  []string `json:"tags"`
			} `json:"server"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode contract fixture: %v", err)
	}
	if fixture.Limits.URL != maxWebClipURLLength ||
		fixture.Limits.Title != maxWebClipTitleLength ||
		fixture.Limits.Content != maxWebClipContentLength {
		t.Fatalf("limit drift: fixture %+v, server (%d, %d, %d)",
			fixture.Limits, maxWebClipURLLength, maxWebClipTitleLength, maxWebClipContentLength)
	}

	// Every golden case prevents JavaScript/Go normalization drift by comparing
	// the actual JS wire payload and the raw input against the same stored note.
	for name, tc := range fixture.Cases {
		t.Run(name, func(t *testing.T) {
			requests := map[string]string{
				// The exact payload asserted by the JavaScript contract test must be accepted and stored identically.
				"javascript_payload": string(tc.Payload),
				// The raw variant independently pins the server's own normalization behavior.
				"raw_input": webClipTestPayload(t, map[string]any{
					"title":     tc.Clip.Title,
					"url":       tc.Clip.URL,
					"content":   tc.Clip.Content,
					"parent_id": tc.Settings.ParentID,
					"tags":      tc.Settings.Tags,
				}),
			}
			for variant, payload := range requests {
				t.Run(variant, func(t *testing.T) {
					s := newTestServer(t)
					s.ingestToken = "secret"
					w := performWebClipRequest(s, http.MethodPost, payload, "secret")
					if w.Code != http.StatusCreated {
						t.Fatalf("status = %d, want 201: %s", w.Code, w.Body.String())
					}
					var got NoteDetail
					if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
						t.Fatalf("decode response: %v", err)
					}
					if diff := cmp.Diff(tc.Server.Title, got.Title); diff != "" {
						t.Fatalf("title mismatch (-want +got):\n%s", diff)
					}
					if diff := cmp.Diff(tc.Server.Body, got.Body); diff != "" {
						t.Fatalf("body mismatch (-want +got):\n%s", diff)
					}
					if diff := cmp.Diff(tc.Server.Tags, got.Tags); diff != "" {
						t.Fatalf("tags mismatch (-want +got):\n%s", diff)
					}
				})
			}
		})
	}
}

func TestHandleWebIngestTrustedRequestMiddleware(t *testing.T) {
	cases := map[string]struct {
		withCookie bool
		wantStatus int
		wantNotes  int
	}{
		// A bearer-only extension request must bypass cookie-oriented origin checks.
		"bearer without cookie allows extension origin": {withCookie: false, wantStatus: http.StatusCreated, wantNotes: 1},
		// An ambient app cookie still requires a trusted origin; credentials omit is load-bearing.
		"cookie with extension origin is refused": {withCookie: true, wantStatus: http.StatusForbidden, wantNotes: 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			s.ingestToken = "secret"
			payload := webClipTestPayload(t, map[string]any{
				"title": "Middleware", "url": "https://example.com", "content": "text",
			})
			req := httptest.NewRequest(http.MethodPost, "/ingest/web", strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Origin", "chrome-extension://abcdef")
			if tc.withCookie {
				req.AddCookie(&http.Cookie{Name: authCookieName, Value: "ambient-session"})
			}
			w := httptest.NewRecorder()
			s.requireTrustedRequest(http.HandlerFunc(s.handleWebIngest)).ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if got := webClipTestNoteCount(t, s); got != tc.wantNotes {
				t.Fatalf("notes = %d, want %d", got, tc.wantNotes)
			}
		})
	}
}
