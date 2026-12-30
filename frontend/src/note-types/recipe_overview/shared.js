// Shared normalization and formatting helpers for the recipe overview.

export function normalizeString(value) {
    return String(value ?? "").trim();
}

export function formatDate(iso) {
    if (!iso) return "";
    try {
        return new Date(iso).toLocaleString();
    } catch {
        return iso;
    }
}

export function normalizeRating(value) {
    const num = Number(value);
    if (!Number.isFinite(num)) return 0;
    return Math.max(0, Math.min(10, Math.round(num)));
}

export function formatRatingStars(rating) {
    const safeRating = normalizeRating(rating);
    return "★".repeat(safeRating) + "☆".repeat(10 - safeRating);
}

/**
 * safeThumbnailSrc — the URL trust boundary for recipe thumbnails.
 *
 * Thumbnail URLs come from two sources: markdown image links extracted from
 * recipe bodies (user content — a javascript:/data: URL must never reach
 * `<img :src>`, and remote URLs are tracking-pixel vectors) and the
 * server-generated /file/<note>/<id> attachment fallback (app-relative,
 * safe). Returns the URL only for absolute http(s) URLs or same-origin
 * /file/<note>/<id> paths; anything else yields null so the <img> is not
 * rendered. The server applies the same http(s)-only rule when extracting
 * body images (pkg/notetype/recipeoverview); this is the independent
 * render-boundary check.
 */
export function safeThumbnailSrc(raw) {
    if (typeof raw !== "string") return null;
    const trimmed = raw.trim();
    if (!trimmed || trimmed.length > 2048) return null;
    // Browsers strip ASCII control characters while parsing URLs, which can
    // smuggle past a scheme check — refuse any URL that contains one.
    // eslint-disable-next-line no-control-regex
    if (/[\x00-\x1f\x7f]/.test(trimmed)) return null;
    if (/^https?:\/\//i.test(trimmed)) return trimmed;
    if (/^\/file\/\d+\/\d+$/.test(trimmed)) return trimmed;
    return null;
}
