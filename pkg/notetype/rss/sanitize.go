package rss

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// Feed-supplied item URLs are UNTRUSTED: whoever publishes a feed — or anyone
// in a position to tamper with a plain-http feed in transit — controls the
// <link> element of every item. The reader binds these URLs to <a :href>
// (Vue sets attributes verbatim, no scheme sanitization), so a "javascript:…"
// link would be a stored XSS waiting for one click — the same boundary the
// mastodon plugin enforces with safeURL/safeHref.
//
// Every item URL therefore passes through safeURL before it is persisted,
// returned, or embedded in an LLM prompt. Callers treat "" as "no link";
// the full-content fetcher independently validates the URL again at fetch
// time (fetchURL), so a dropped link is simply never fetched.

// maxURLLength caps any feed-supplied item URL.
const maxURLLength = 2048

// safeURL returns the trimmed URL only when it is an absolute http(s) URL of
// reasonable length — anything else (javascript:, data:, vbscript:, relative
// or unparseable junk) is dropped to "".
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
