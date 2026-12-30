package mastodon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// allowPrivateHosts is a test seam: tests flip it to true so they can serve
// the Mastodon API from httptest listeners on 127.0.0.1. Production leaves
// it false and the SSRF guard refuses dials to private/loopback/link-local
// addresses — a user-entered instance URL must not be able to poke the
// server's own LAN endpoints.
var allowPrivateHosts = false

// publicDialEnvOverride is the documented escape hatch for self-hosters who
// deliberately run their Mastodon instance on an internal server: setting
// MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS=1 disables the SSRF dial guard.
func init() {
	if os.Getenv("MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS") == "1" {
		allowPrivateHosts = true
	}
}

// SetAllowPrivateHostsForTest flips the dial-guard seam for cross-package
// tests (internal/server serves its mock instance from an httptest listener
// on 127.0.0.1). Production code never calls it.
func SetAllowPrivateHostsForTest(v bool) {
	allowPrivateHosts = v
}

const (
	apiBodyLimit    = 2 << 20 // 2 MiB response cap
	apiUserAgent    = "MentisEternaMastodon/1.0"
	apiTimeout      = 20 * time.Second
	apiMaxRedirects = 5
)

// newAPIClient builds the HTTP client. The dialer's Control hook runs after
// DNS resolution with the concrete IP, so every dial — including TLS and
// each redirect hop — is checked against private address space (same guard
// as the RSS fetcher).
func newAPIClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			if allowPrivateHosts {
				return nil
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return nil
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("mastodon: refuse dial to %s: unparseable address", address)
			}
			// Unified with the LLM guard (llm.IsPublicIP): also refuses
			// CGNAT/Tailscale 100.64.0.0/10 and general multicast.
			if !llm.IsPublicIP(ip) {
				return fmt.Errorf("mastodon: refuse dial to non-public address %s (SSRF guard)", ip)
			}
			return nil
		},
	}

	transport := &http.Transport{
		// Proxy deliberately nil: with ProxyFromEnvironment the Control hook
		// would see the PROXY's dial, not the target's — the per-dial guard
		// would be bypassed whenever HTTP(S)_PROXY is set. Self-hosters have
		// the documented MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS escape hatch.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}

	return &http.Client{
		Timeout:   apiTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= apiMaxRedirects {
				return fmt.Errorf("mastodon: stopped after %d redirects", len(via))
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("mastodon: redirect to non-http scheme %q refused", req.URL.Scheme)
			}
			return nil
		},
	}
}

// sharedAPIClient is the process-wide client (cookieless, pooled).
var sharedAPIClient = newAPIClient()

// apiError is a non-2xx Mastodon API response.
type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("mastodon: API status %d: %s", e.Status, trimForJSON(e.Body, 300))
}

// apiCall performs one authenticated Mastodon API call. method/body may be
// empty (GET without a body); payload, when non-nil, is sent as JSON.
func apiCall(ctx context.Context, instance, token, method, path string, payload any) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(instance), "/")
	if base == "" {
		return nil, fmt.Errorf("mastodon: no instance configured")
	}
	if token == "" {
		return nil, fmt.Errorf("mastodon: no access token configured")
	}

	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("mastodon: marshal request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, fmt.Errorf("mastodon: build request: %w", err)
	}
	req.Header.Set("User-Agent", apiUserAgent)
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := sharedAPIClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10)) }()
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, apiBodyLimit))
	if err != nil {
		return nil, fmt.Errorf("mastodon: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &apiError{Status: resp.StatusCode, Body: string(data)}
	}
	return data, nil
}

// apiFormPost performs one UNAUTHENTICATED form-encoded POST against the
// instance (the OAuth endpoints /api/v1/apps and /oauth/token take no bearer
// token). The same shared client — and therefore the same SSRF dial guard —
// applies.
func apiFormPost(ctx context.Context, instance, path string, form url.Values) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(instance), "/")
	if base == "" {
		return nil, fmt.Errorf("mastodon: no instance configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("mastodon: build request: %w", err)
	}
	req.Header.Set("User-Agent", apiUserAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := sharedAPIClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10)) }()
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, apiBodyLimit))
	if err != nil {
		return nil, fmt.Errorf("mastodon: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &apiError{Status: resp.StatusCode, Body: string(data)}
	}
	return data, nil
}

// appRegistration is the slice of POST /api/v1/apps this app needs.
// Mastodon documents client_id as a string; some builds return the numeric
// id as "id" instead — both shapes are accepted.
type appRegistration struct {
	ID     string `json:"client_id"`
	AltID  string `json:"id"`
	Secret string `json:"client_secret"`
}

// createApp registers MentisEterna as an OAuth application on the instance
// and returns the client credentials for the authorization-code flow.
// clientName is the app name the instance shows under posts ("via <name>")
// and clientWebsite is where that attribution links to; empty values fall
// back to the defaults. Both are fixed per registration — changing the
// note's settings takes effect on the NEXT start_oauth.
func createApp(ctx context.Context, instance, clientName, clientWebsite, redirectURI string) (clientID, clientSecret string, err error) {
	if strings.TrimSpace(clientName) == "" {
		clientName = defaultClientName
	}
	if strings.TrimSpace(clientWebsite) == "" {
		clientWebsite = defaultClientWebsite
	}
	form := url.Values{
		"client_name":   {clientName},
		"redirect_uris": {redirectURI},
		"scopes":        {OAuthScopes},
		"website":       {clientWebsite},
	}
	data, err := apiFormPost(ctx, instance, "/api/v1/apps", form)
	if err != nil {
		return "", "", err
	}
	var app appRegistration
	if err := json.Unmarshal(data, &app); err != nil {
		return "", "", fmt.Errorf("mastodon: decode app registration: %w", err)
	}
	// Mastodon documents client_id as a string, but some builds return it
	// as a numeric id field; accept either shape.
	if app.ID != "" {
		return app.ID, app.Secret, nil
	}
	if app.AltID != "" {
		return app.AltID, app.Secret, nil
	}
	return "", "", fmt.Errorf("mastodon: app registration response carries no client_id")
}

// tokenResponse is the slice of POST /oauth/token this app needs.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
}

// exchangeCode swaps the authorization code from the /oauth/authorize
// redirect for a user access token (OAuth 2.0 authorization-code grant).
func exchangeCode(ctx context.Context, instance, clientID, clientSecret, redirectURI, code string) (string, error) {
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"redirect_uri":  {redirectURI},
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"scope":         {OAuthScopes},
	}
	data, err := apiFormPost(ctx, instance, "/oauth/token", form)
	if err != nil {
		return "", err
	}
	var tok tokenResponse
	if err := json.Unmarshal(data, &tok); err != nil {
		return "", fmt.Errorf("mastodon: decode token response: %w", err)
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("mastodon: token response carries no access_token")
	}
	return tok.AccessToken, nil
}

// Account is the slice of a Mastodon account this app needs.
type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Acct        string `json:"acct"`
	DisplayName string `json:"display_name"`
	URL         string `json:"url"`
	Avatar      string `json:"avatar"`
}

// Status is the slice of a Mastodon status this app needs.
type Status struct {
	ID         string `json:"id"`
	URL        string `json:"url"`
	Content    string `json:"content"` // HTML from the instance
	Visibility string `json:"visibility"`
	CreatedAt  string `json:"created_at"`
}

// PostResult is the outcome of the post_status action.
type PostResult struct {
	ID         string `json:"id"`
	URL        string `json:"url,omitempty"`
	Text       string `json:"text"`
	Visibility string `json:"visibility"`
	CreatedAt  string `json:"created_at,omitempty"`
}

// verifyCredentials calls GET /api/v1/accounts/verify_credentials.
func verifyCredentials(ctx context.Context, instance, token string) (Account, error) {
	data, err := apiCall(ctx, instance, token, http.MethodGet, "/api/v1/accounts/verify_credentials", nil)
	if err != nil {
		return Account{}, err
	}
	var acct Account
	if err := json.Unmarshal(data, &acct); err != nil {
		return Account{}, fmt.Errorf("mastodon: decode verify_credentials: %w", err)
	}
	// The account is instance-supplied (and federated display data is
	// remote-supplied): bound it before it is cached or returned.
	return sanitizeAccount(acct), nil
}

// postStatus calls POST /api/v1/statuses and returns the created status.
func postStatus(ctx context.Context, instance, token, status, visibility string) (PostResult, error) {
	payload := map[string]string{"status": status}
	if visibility == "" {
		visibility = DefaultVisibility
	}
	payload["visibility"] = visibility
	data, err := apiCall(ctx, instance, token, http.MethodPost, "/api/v1/statuses", payload)
	if err != nil {
		return PostResult{}, err
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return PostResult{}, fmt.Errorf("mastodon: decode status: %w", err)
	}
	return PostResult{
		ID: capText(st.ID, maxNameLength),
		// The instance (fully user-chosen, so only semi-trusted) reports
		// the status URL and its own HTML rendering of the text — bound
		// both before they cross into any response.
		URL:        safeURL(st.URL),
		Text:       capText(htmlToText(st.Content), maxStatusTextLength),
		Visibility: st.Visibility,
		CreatedAt:  st.CreatedAt,
	}, nil
}

// rawNotification is one entry of GET /api/v1/notifications (only the fields
// this app surfaces).
type rawNotification struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	CreatedAt string  `json:"created_at"`
	Account   Account `json:"account"`
	Status    *Status `json:"status"`
}

// fetchNotifications calls GET /api/v1/notifications and returns the raw
// entries (newest first, as the API orders them).
func fetchNotifications(ctx context.Context, instance, token string) ([]rawNotification, error) {
	data, err := apiCall(ctx, instance, token, http.MethodGet, "/api/v1/notifications?limit=40", nil)
	if err != nil {
		return nil, err
	}
	var out []rawNotification
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("mastodon: decode notifications: %w", err)
	}
	return out, nil
}

// htmlToText flattens Mastodon's HTML status content into plain text:
// tags are stripped and the common entities are decoded. Notification
// content is only ever displayed as text here — never re-rendered as HTML.
func htmlToText(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case inTag:
			// skip tag innards
		default:
			b.WriteRune(r)
		}
	}
	out := htmlEntityReplacer.Replace(b.String())
	// Collapse tag-boundary whitespace runs into single spaces.
	var c strings.Builder
	space := false
	for _, r := range out {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && c.Len() > 0 {
			c.WriteRune(' ')
		}
		space = false
		c.WriteRune(r)
	}
	return strings.TrimSpace(c.String())
}

var replacerPairs = []string{
	"&amp;", "&",
	"&lt;", "<",
	"&gt;", ">",
	"&quot;", "\"",
	"&#39;", "'",
	"&#x27;", "'",
	"&apos;", "'",
	"&nbsp;", " ",
}

var htmlEntityReplacer = strings.NewReplacer(replacerPairs...)
