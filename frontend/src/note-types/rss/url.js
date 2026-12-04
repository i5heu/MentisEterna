/**
 * safeHref — the URL trust boundary for RSS-supplied links.
 *
 * Item URLs originate from the subscribed feeds' <link> elements — and,
 * for plain-http feeds, from anyone in a position to tamper with the feed
 * in transit — never from the app itself. The reader binds them to
 * `<a :href>`, and Vue sets attributes verbatim (no scheme sanitization),
 * so a "javascript:" URL would be a stored XSS waiting for one click.
 * The server already drops non-http(s) URLs before persisting anything
 * (pkg/notetype/rss/sanitize.go); this is the second, independent check at
 * the render boundary.
 *
 * Returns the URL only when it is an absolute http(s) URL; anything else
 * (javascript:, data:, vbscript:, protocol-relative, relative, unparseable,
 * control characters, non-strings) yields null so Vue omits the href
 * attribute entirely and the element is not a link at all.
 */
export function safeHref(raw) {
    if (typeof raw !== "string") return null;
    const trimmed = raw.trim();
    if (!/^https?:\/\//i.test(trimmed)) return null;
    // Browsers strip ASCII control characters while parsing URLs, which
    // can smuggle past a scheme check — refuse any URL that contains one.
    for (let i = 0; i < trimmed.length; i++) {
        const c = trimmed.charCodeAt(i);
        if (c < 0x20 || c === 0x7f) return null;
    }
    let u;
    try {
        u = new URL(trimmed);
    } catch {
        return null;
    }
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    return u.href;
}

/**
 * itemHref picks the external link target of one stored article: only an
 * absolute http(s) URL ever becomes a href — never anything else.
 */
export function itemHref(item) {
    return safeHref(item?.url);
}

/**
 * isInsecureFeedURL reports whether a feed URL is plain http: the feed has
 * no transport integrity, so an on-path attacker can rewrite its contents
 * (article text, links — everything). The editor shows a "⚠ http" warning
 * chip next to such feeds; https is the norm.
 */
export function isInsecureFeedURL(raw) {
    if (typeof raw !== "string") return false;
    return raw.trim().toLowerCase().startsWith("http://");
}
