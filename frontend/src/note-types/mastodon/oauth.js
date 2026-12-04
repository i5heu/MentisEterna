/**
 * redirectBaseMismatch — the OAuth redirect-base guard.
 *
 * start_oauth registers the URL the instance bounces the browser back to
 * after authorization: redirect_base + /oauth/mastodon/callback. The server
 * prefers [server] public_base_url over the origin of the tab that started
 * the flow — deliberately, so SSH/VS Code port-forwards never register a
 * localhost origin. But when public_base_url does not match where the app
 * is actually reachable, the callback tab lands on an origin that cannot
 * serve it and the login dies with a 404 (the classic case: the app is
 * served on https://host:8443 while config.toml says https://host — the
 * port is missing from the bounce URL).
 *
 * The server reports the redirect base it actually registered
 * (start_oauth → redirect_base); this helper compares it with the origin
 * the user is browsing on. Returns null when both are known and equal
 * (or when either is not a usable http(s) origin — nothing to compare),
 * otherwise the registered base, which the settings panel renders as a
 * warning.
 */
export function redirectBaseMismatch(tabOrigin, redirectBase) {
    const tab = normalizeOrigin(tabOrigin);
    const base = normalizeOrigin(redirectBase);
    if (!tab || !base) return null;
    return tab === base ? null : base;
}

/**
 * normalizeOrigin reduces an origin string to its canonical form for
 * comparison: trimmed, http(s) only, default ports folded away
 * (https://host:443 === https://host — the URL constructor does this).
 * Returns null for anything unparseable.
 */
function normalizeOrigin(raw) {
    if (typeof raw !== "string") return null;
    const trimmed = raw.trim();
    if (!trimmed) return null;
    let u;
    try {
        u = new URL(trimmed);
    } catch {
        return null;
    }
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    return u.origin;
}
