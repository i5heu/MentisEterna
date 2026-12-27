package mastodon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The tests in this file exercise the HTTP client layer directly. They must
// NOT run in parallel: the SSRF-guard seam (allowPrivateHosts) is package
// global and TestMain enables it for the mock-instance tests.

// TestCovmasSSRFGuardRefusesLoopback pins the dial-time SSRF guard: with the
// seam disabled, a client must refuse to dial a loopback listener (a
// user-entered instance URL must not be able to poke the server's own LAN
// endpoints); with the seam enabled the same client dials fine. Failure mode
// prevented: the guard being compiled out or checked against the hostname
// instead of the resolved IP.
func TestCovmasSSRFGuardRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	allowPrivateHosts = false
	defer func() { allowPrivateHosts = true }() // restore the TestMain contract

	client := newAPIClient()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/v1/x", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if _, err := client.Do(req); err == nil {
		t.Fatal("dial to a loopback listener must be refused while the guard is on")
	} else if !strings.Contains(err.Error(), "SSRF guard") && !strings.Contains(err.Error(), "refuse dial") {
		t.Fatalf("error must name the SSRF guard, got %v", err)
	}

	// The seam is read at DIAL time: flipping it lets the very same client
	// through (this is what the mock-instance tests rely on).
	allowPrivateHosts = true
	if _, err := client.Do(req); err != nil {
		t.Fatalf("dial must succeed with the seam enabled, got %v", err)
	}
}

// TestCovmasCheckRedirect pins the redirect policy: http(s) hops are
// followed, non-http schemes are refused (a redirect must never bounce the
// client onto javascript:/file:), and the hop count is bounded.
func TestCovmasCheckRedirect(t *testing.T) {
	client := newAPIClient()
	mkReq := func(scheme string) *http.Request {
		return &http.Request{URL: &url.URL{Scheme: scheme, Host: "example.org"}}
	}

	// A normal http hop is allowed.
	if err := client.CheckRedirect(mkReq("https"), []*http.Request{{}}); err != nil {
		t.Errorf("http redirect must be allowed, got %v", err)
	}
	// A non-http scheme must be refused.
	if err := client.CheckRedirect(mkReq("javascript"), []*http.Request{{}}); err == nil {
		t.Error("redirect to a non-http scheme must be refused")
	}
	// The hop bound must stop redirect loops.
	via := make([]*http.Request, apiMaxRedirects)
	if err := client.CheckRedirect(mkReq("https"), via); err == nil {
		t.Error("redirects beyond the cap must be refused")
	}
}

// TestCovmasSetAllowPrivateHostsForTest pins the exported test seam itself
// (cross-package tests such as internal/server's mock instance use it).
func TestCovmasSetAllowPrivateHostsForTest(t *testing.T) {
	defer func() { allowPrivateHosts = true }() // restore the TestMain contract
	SetAllowPrivateHostsForTest(false)
	if allowPrivateHosts {
		t.Fatal("setter(false) must clear the seam")
	}
	SetAllowPrivateHostsForTest(true)
	if !allowPrivateHosts {
		t.Fatal("setter(true) must set the seam")
	}
}

// TestCovmasAPICallEdges pins the authenticated-call contract: missing
// instance/token fail before any dial, un-marshalable payloads and invalid
// methods fail at request build, non-2xx surfaces a typed *apiError, and a
// trailing-slash instance is normalized. Failure mode prevented: a 500 from
// the instance being swallowed, or credentials leaking into a malformed
// request.
func TestCovmasAPICallEdges(t *testing.T) {
	ctx := context.Background()

	// No instance / no token: caller errors, no network.
	if _, err := apiCall(ctx, "", "tok", http.MethodGet, "/x", nil); err == nil {
		t.Error("empty instance must fail")
	}
	if _, err := apiCall(ctx, "https://example.org", "", http.MethodGet, "/x", nil); err == nil {
		t.Error("empty token must fail")
	}
	// An un-marshalable payload fails at marshal time.
	if _, err := apiCall(ctx, "https://example.org", "tok", http.MethodPost, "/x",
		map[string]any{"bad": func() {}}); err == nil {
		t.Error("un-marshalable payload must fail")
	}
	// An invalid HTTP method fails at request build.
	if _, err := apiCall(ctx, "https://example.org", "tok", "bad method", "/x", nil); err == nil {
		t.Error("invalid method must fail")
	}

	// Non-2xx surfaces a typed apiError carrying the status.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer srv.Close()
	_, err := apiCall(ctx, srv.URL, "tok", http.MethodGet, "/x", nil)
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		t.Fatalf("non-2xx must surface *apiError, got %T: %v", err, err)
	}
	if apiErr.Status != http.StatusInternalServerError {
		t.Errorf("apiError.Status = %d, want 500", apiErr.Status)
	}
	if !strings.Contains(apiErr.Error(), "500") {
		t.Errorf("apiError text must carry the status, got %q", apiErr.Error())
	}

	// Success: headers reach the instance, trailing slash is trimmed, and
	// the response body is returned.
	var gotAuth, gotUA, gotPath string
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer okSrv.Close()
	data, err := apiCall(ctx, okSrv.URL+"/", "tok-1", http.MethodGet, "/api/v1/y", nil)
	if err != nil {
		t.Fatalf("apiCall: %v", err)
	}
	if string(data) != `{"ok":true}` {
		t.Errorf("body = %s", data)
	}
	if gotAuth != "Bearer tok-1" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotUA != apiUserAgent {
		t.Errorf("User-Agent = %q, want %q", gotUA, apiUserAgent)
	}
	if gotPath != "/api/v1/y" {
		t.Errorf("path = %q (trailing-slash instance must not double the slash)", gotPath)
	}
}

// TestCovmasAPIFormPostEdges pins the unauthenticated form POST used by the
// OAuth endpoints: no instance fails fast, non-2xx is a typed apiError, and
// the form reaches the instance form-encoded with no bearer token.
func TestCovmasAPIFormPostEdges(t *testing.T) {
	ctx := context.Background()
	if _, err := apiFormPost(ctx, "", "/oauth/token", url.Values{}); err == nil {
		t.Error("empty instance must fail")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("form posts must not carry a bearer token")
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
			t.Errorf("Content-Type = %q", ct)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "authorization_code" {
			t.Errorf("form field missing: %v", r.PostForm)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()
	_, err := apiFormPost(ctx, srv.URL, "/oauth/token", url.Values{"grant_type": {"authorization_code"}})
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("non-2xx form post must surface *apiError 400, got %v", err)
	}
}

// TestCovmasCreateAppShapes pins the app-registration response handling:
// both the documented client_id shape and the numeric-id fallback are
// accepted, an id-less response fails, defaults apply for empty identity
// fields, and instance errors propagate.
func TestCovmasCreateAppShapes(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		response string
		status   int
		wantID   string
		wantErr  bool
	}{
		// The documented shape.
		"client_id shape": {response: `{"client_id":"cid","client_secret":"sec"}`, wantID: "cid"},
		// Some builds return the numeric id as "id" instead.
		"numeric id shape": {response: `{"id":"999","client_secret":"sec"}`, wantID: "999"},
		// No id at all: the registration is unusable, fail loudly.
		"no id": {response: `{"client_secret":"sec"}`, wantErr: true},
		// Malformed JSON must fail, not yield empty credentials.
		"invalid json": {response: `not json`, wantErr: true},
		// Instance errors propagate.
		"server error": {response: `{"error":"nope"}`, status: http.StatusInternalServerError, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := tc.status
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			id, secret, err := createApp(ctx, srv.URL, "My App", "https://my.example", "https://app.example"+OAuthCallbackPath)
			if (err != nil) != tc.wantErr {
				t.Fatalf("createApp error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if id != tc.wantID || secret != "sec" {
				t.Errorf("credentials = (%q, %q), want (%q, sec)", id, secret, tc.wantID)
			}
		})
	}

	// Empty identity fields fall back to the built-in defaults; custom
	// values pass through verbatim (fixed per registration).
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm
		_, _ = fmt.Fprint(w, `{"client_id":"cid","client_secret":"sec"}`)
	}))
	defer srv.Close()
	if _, _, err := createApp(ctx, srv.URL, "  ", "", "https://app.example"+OAuthCallbackPath); err != nil {
		t.Fatalf("createApp with empty identity: %v", err)
	}
	if gotForm.Get("client_name") != defaultClientName {
		t.Errorf("default client_name = %q, want %q", gotForm.Get("client_name"), defaultClientName)
	}
	if gotForm.Get("website") != defaultClientWebsite {
		t.Errorf("default website = %q, want %q", gotForm.Get("website"), defaultClientWebsite)
	}
	if gotForm.Get("scopes") != OAuthScopes {
		t.Errorf("scopes = %q, want %q", gotForm.Get("scopes"), OAuthScopes)
	}
}

// TestCovmasExchangeCodeEdges pins the token exchange: malformed responses
// and token-less responses fail loudly, instance errors propagate, and the
// grant carries every field the instance expects.
func TestCovmasExchangeCodeEdges(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		response string
		status   int
		wantTok  string
		wantErr  bool
	}{
		"ok":              {response: `{"access_token":"tok-1","token_type":"Bearer"}`, wantTok: "tok-1"},
		"no access_token": {response: `{"token_type":"Bearer"}`, wantErr: true},
		"invalid json":    {response: `nope`, wantErr: true},
		"server error":    {response: `{"error":"invalid_grant"}`, status: http.StatusBadRequest, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			var gotForm url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				gotForm = r.PostForm
				status := tc.status
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			tok, err := exchangeCode(ctx, srv.URL, "cid", "csec", "https://app.example"+OAuthCallbackPath, "the-code")
			if (err != nil) != tc.wantErr {
				t.Fatalf("exchangeCode error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tok != tc.wantTok {
				t.Errorf("token = %q, want %q", tok, tc.wantTok)
			}
			// The grant must carry the full authorization-code payload.
			for k, want := range map[string]string{
				"client_id": "cid", "client_secret": "csec",
				"redirect_uri": "https://app.example" + OAuthCallbackPath,
				"grant_type":   "authorization_code",
				"code":         "the-code",
				"scope":        OAuthScopes,
			} {
				if gotForm.Get(k) != want {
					t.Errorf("form %s = %q, want %q", k, gotForm.Get(k), want)
				}
			}
		})
	}
}

// TestCovmasVerifyCredentialsSanitizes pins the account boundary: the
// instance-supplied account is bounded before it is cached or returned —
// script URLs dropped, over-long names capped — and malformed JSON fails.
func TestCovmasVerifyCredentialsSanitizes(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":"1","username":"alice","acct":"alice@evil.example",
			"display_name":"`+strings.Repeat("X", 900)+`",
			"url":"javascript:alert(1)","avatar":"data:image/svg+xml,<svg/>"}`)
	}))
	defer srv.Close()
	acct, err := verifyCredentials(ctx, srv.URL, "tok")
	if err != nil {
		t.Fatalf("verifyCredentials: %v", err)
	}
	if acct.URL != "" || acct.Avatar != "" {
		t.Errorf("script URLs must be dropped from the account, got %+v", acct)
	}
	if n := len([]rune(acct.DisplayName)); n > maxNameLength+1 {
		t.Errorf("display name not capped: %d runes", n)
	}
	if acct.Acct != "alice@evil.example" {
		t.Errorf("short fields must survive: %+v", acct)
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `not json`)
	}))
	defer badSrv.Close()
	if _, err := verifyCredentials(ctx, badSrv.URL, "tok"); err == nil {
		t.Error("malformed verify_credentials response must fail")
	}
}

// TestCovmasPostStatusEdges pins the posting call: empty visibility defaults
// to public, malformed responses fail, and instance errors propagate.
func TestCovmasPostStatusEdges(t *testing.T) {
	ctx := context.Background()

	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = fmt.Fprint(w, `{"id":"7","url":"https://example.org/@a/7","content":"<p>hi</p>","visibility":"public","created_at":"2026-06-01T12:00:00.000Z"}`)
	}))
	defer srv.Close()

	// Empty visibility must be sent as the public default.
	res, err := postStatus(ctx, srv.URL, "tok", "hello", "")
	if err != nil {
		t.Fatalf("postStatus: %v", err)
	}
	if gotBody["visibility"] != DefaultVisibility {
		t.Errorf("visibility sent = %v, want %q", gotBody["visibility"], DefaultVisibility)
	}
	if res.ID != "7" || res.Text != "hi" {
		t.Errorf("result = %+v", res)
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `not json`)
	}))
	defer badSrv.Close()
	if _, err := postStatus(ctx, badSrv.URL, "tok", "hi", "public"); err == nil {
		t.Error("malformed status response must fail")
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer errSrv.Close()
	if _, err := postStatus(ctx, errSrv.URL, "tok", "hi", "public"); err == nil {
		t.Error("instance errors must propagate")
	}
}

// TestCovmasFetchNotificationsEdges pins the notifications fetch: malformed
// JSON and non-2xx fail (the cron must see the failure, not store nothing
// silently).
func TestCovmasFetchNotificationsEdges(t *testing.T) {
	ctx := context.Background()

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `not json`)
	}))
	defer badSrv.Close()
	if _, err := fetchNotifications(ctx, badSrv.URL, "tok"); err == nil {
		t.Error("malformed notifications response must fail")
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer errSrv.Close()
	if _, err := fetchNotifications(ctx, errSrv.URL, "tok"); err == nil {
		t.Error("non-2xx notifications response must fail")
	}

	// The limit parameter reaches the instance (the app pulls the latest 40).
	var gotQuery string
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = fmt.Fprint(w, `[]`)
	}))
	defer okSrv.Close()
	items, err := fetchNotifications(ctx, okSrv.URL, "tok")
	if err != nil {
		t.Fatalf("fetchNotifications: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("empty list must decode to zero items, got %d", len(items))
	}
	if !strings.Contains(gotQuery, "limit=40") {
		t.Errorf("query = %q, want limit=40", gotQuery)
	}
}

// TestCovmasHTMLToTextEdges pins the flattener's malformed-markup behavior:
// unclosed and stray tags never leak markup into the plain-text rendering,
// and entities decode exactly once.
func TestCovmasHTMLToTextEdges(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		// Nested tags flatten to their text content.
		"nested tags": {in: "<p>a<b>b</b>c</p>", want: "abc"},
		// An unclosed tag still yields the text before it.
		"unclosed tag": {in: "<p>hello", want: "hello"},
		// A stray closing angle bracket is dropped, not rendered.
		"stray bracket": {in: "a>b", want: "ab"},
		// Entities decode exactly once.
		"entities": {in: "&lt;tag&gt; &amp; &#39;x&#39;", want: "<tag> & 'x'"},
		// Tag-boundary whitespace collapses to single spaces.
		"block whitespace": {in: "<p>a</p>\n\n<p>b</p>", want: "a b"},
		// Empty input is empty output.
		"empty": {in: "", want: ""},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			if got := htmlToText(tc.in); got != tc.want {
				t.Fatalf("htmlToText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
