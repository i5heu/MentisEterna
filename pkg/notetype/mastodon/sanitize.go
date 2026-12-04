package mastodon

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// Instance-supplied data is UNTRUSTED: a hostile instance — or, through
// federation, any remote fediverse server that mentions/follows the user —
// controls notification account URLs, status URLs, avatars, and display
// names. The UI binds these URLs to <a href> (Vue sets attributes verbatim,
// no scheme sanitization), so a "javascript:…" URL would be a stored XSS
// waiting for one click. Everything the Mastodon API returns therefore
// passes through this boundary before it is persisted, returned, or cached.

const (
	// maxURLLength caps any instance-supplied URL.
	maxURLLength = 2048
	// maxNameLength caps account handles / display names / types / ids.
	maxNameLength = 500
	// maxStatusTextLength caps a flattened status body (instances usually
	// limit statuses to ~500 chars; a hostile remote could send more).
	maxStatusTextLength = 2000
)

// safeURL returns the trimmed URL only when it is an absolute http(s) URL of
// reasonable length — anything else (javascript:, data:, vbscript:, relative
// or unparseable junk) is dropped to "". Callers treat "" as "no link".
func safeURL(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	if utf8.RuneCountInString(t) > maxURLLength {
		return ""
	}
	u, err := url.Parse(t)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	// Browsers strip ASCII control characters while parsing URLs, which can
	// smuggle past a scheme check — refuse any URL that contains one.
	if strings.IndexFunc(t, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return ""
	}
	return t
}

// capText truncates a free-text field to max runes (appending an ellipsis
// when it actually truncates). Used on untrusted text before persisting it.
func capText(raw string, max int) string {
	t := strings.TrimSpace(raw)
	if utf8.RuneCountInString(t) <= max {
		return t
	}
	r := []rune(t)
	return string(r[:max]) + "…"
}

// sanitizeAccount bounds every field of an instance-reported account so the
// cached account_json and every response that carries an Account are safe to
// render (URLs survive only as http(s), names are capped).
func sanitizeAccount(a Account) Account {
	return Account{
		ID:          capText(a.ID, maxNameLength),
		Username:    capText(a.Username, maxNameLength),
		Acct:        capText(a.Acct, maxNameLength),
		DisplayName: capText(a.DisplayName, maxNameLength),
		URL:         safeURL(a.URL),
		Avatar:      safeURL(a.Avatar),
	}
}
