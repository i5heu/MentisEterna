// Pure timeline logic for the RSS reader note — the gridfinity dashboard.js
// pattern: no Vue, no API, fully unit-testable. The component's computeds
// delegate here; sort/filter stay client-side so switching modes is instant
// (no re-fetch).

// State/feed filters from the reader toolbar. state "all" keeps everything;
// feedId 0 means "no feed selected".
export function filterItems(items, { state = "all", feedId = 0 } = {}) {
    if (!Array.isArray(items)) return [];
    return items.filter((it) => {
        if (state !== "all" && it.state !== state) {
            return false;
        }
        if (feedId && it.feed_id !== feedId) {
            return false;
        }
        return true;
    });
}

// Timeline ordering applied on top of the backend's date order.
//   "unread" (default) — unread articles first, ranked by points, then newest
//   "score"            — ranked by points, then newest
//   "old"              — reversed backend order (oldest first)
//   "new" (or unknown) — backend order untouched
export function sortItems(items, mode = "unread") {
    const sorted = items.slice();
    const points = (it) => Number(it.points) || 0;
    const date = (it) => String(it.published_at || "");
    if (mode === "score") {
        sorted.sort((a, b) => points(b) - points(a) || date(b).localeCompare(date(a)));
    } else if (mode === "old") {
        sorted.reverse();
    } else if (mode === "unread") {
        const isRead = (it) => (it.state === "read" ? 1 : 0);
        sorted.sort(
            (a, b) =>
                isRead(a) - isRead(b) ||
                points(b) - points(a) ||
                date(b).localeCompare(date(a)),
        );
    }
    return sorted;
}

// "12 Mar 2026"-style locale date for the modal header; the raw string when
// unparsable, "" when absent.
export function publishedLabel(publishedAt) {
    if (!publishedAt) return "";
    const d = new Date(publishedAt);
    if (Number.isNaN(d.getTime())) return publishedAt;
    return d.toLocaleDateString(undefined, {
        year: "numeric",
        month: "short",
        day: "numeric",
    });
}

// Ranking points with one decimal, for the modal header.
export function formatPoints(meta) {
    return Number(meta?.points ?? 0).toFixed(1);
}

// An evaluation score with two decimals, for the modal's metric grid.
export function formatEval(meta, field) {
    return Number(meta?.[field] ?? 0).toFixed(2);
}

// Humans-affected estimates are stored in millions; render large ones in
// billions ("1.2B"), small ones verbatim ("3M").
export function formatMillions(millions) {
    const n = Number(millions) || 0;
    if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}B`;
    return `${n}M`;
}

// The one-line humans-affected summary from an evaluated item's four
// direct/indirect now/future estimates; "" when unevaluated or all zero.
export function evaluationHumansLine(meta) {
    if (!meta || !meta.evaluated) return "";
    const nowD = Number(meta.affected_now_direct ?? 0);
    const nowI = Number(meta.affected_now_indirect ?? 0);
    const futD = Number(meta.affected_future_direct ?? 0);
    const futI = Number(meta.affected_future_indirect ?? 0);
    if (!nowD && !nowI && !futD && !futI) return "";
    return `Humans affected: now ${formatMillions(nowD)} direct / ${formatMillions(nowI)} indirect · future ${formatMillions(futD)} direct / ${formatMillions(futI)} indirect`;
}

// The three telegraph F/O/Q sections of a structured summary, empty sections
// dropped; [] when no summary is stored.
export function digestSections(structuredSummary) {
    if (!structuredSummary) return [];
    return [
        { title: "What has changed in reality?", lines: structuredSummary.what_changed || [] },
        { title: "Why has reality changed?", lines: structuredSummary.why || [] },
        { title: "What are the new implications?", lines: structuredSummary.implications || [] },
    ].filter((sec) => sec.lines.length > 0);
}

// The card/modal headline: the summarizer's generated factual anti-clickbait
// title when one is stored, else the feed's original title. Mirrors the
// backend's savedNoteTitle.
export function headline(item) {
    const generated = item?.structured_summary?.title;
    return generated || item?.title || "";
}

// The Go summarizeEligible mirror (view.go): which articles the summarize
// drains consider work. gate <= 0 disables the gate; otherwise the article
// needs a finished classification and must be legacy-unevaluated (exempt) or
// score at/above the gate. Drives the pending spinner on cards — a below-bar
// article must not claim "summarizing…" forever.
export function summaryEligible(item, gate) {
    const g = Number(gate) || 0;
    if (g <= 0) return true;
    if (item?.classify_status !== "done") return false;
    if (!item?.evaluated) return true;
    return Number(item?.points ?? 0) >= g;
}
