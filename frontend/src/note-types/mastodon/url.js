/**
 * safeHref — the URL trust boundary for Mastodon-supplied links.
 *
 * Notification and post URLs originate from the Mastodon instance API and,
 * through federation, ultimately from arbitrary remote fediverse servers —
 * never from the app itself. The note-type component binds them to
 * `<a :href>`, and Vue sets attributes verbatim (no scheme sanitization),
 * so a "javascript:" URL would be a stored XSS waiting for one click.
 * The server already drops non-http(s) URLs before persisting anything
 * (pkg/notetype/mastodon/sanitize.go); this is the second, independent
 * check at the render boundary.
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
 * notifHref picks the link target for one stored notification: the status
 * URL when usable, else the account URL — never anything non-http(s).
 */
export function notifHref(n) {
    return safeHref(n?.status_url) || safeHref(n?.account_url) || null;
}
