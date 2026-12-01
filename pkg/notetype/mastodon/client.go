package mastodon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode"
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
			if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
				ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
				return fmt.Errorf("mastodon: refuse dial to private address %s (SSRF guard)", ip)
			}
			return nil
		},
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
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
	return acct, nil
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
		ID:         st.ID,
		URL:        st.URL,
		Text:       htmlToText(st.Content),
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
