<template>
    <div class="rss-item" :class="{ 'rss-item-dimmed': dimmed }">
        <div class="rss-item-head">
            <button
                class="rss-item-title"
                :title="headlineTooltip"
                @click="$emit('open')"
            >
                {{ headline || "(untitled)" }}
            </button>
            <!-- The external link is feed-supplied: only an absolute http(s)
                 URL may become a href (url.js safeHref) — a javascript:
                 link from a hostile feed must render link-less. -->
            <a
                v-if="extHref"
                class="rss-ext"
                :href="extHref"
                target="_blank"
                rel="noopener noreferrer"
                title="Open the original page in a new tab"
                >↗</a
            >
            <button
                v-if="item.state === 'starred'"
                class="btn-ghost btn-sm rss-star"
                title="Unstar"
                @click="$emit('mark', item.state === 'new' ? 'new' : 'read')"
            >
                ★
            </button>
            <button
                v-else
                class="btn-ghost btn-sm rss-star"
                title="Star"
                @click="$emit('mark', 'starred')"
            >
                ☆
            </button>
        </div>
        <div class="rss-item-badges">
            <span
                v-if="item.evaluated"
                class="rss-badge rss-badge-points"
                :class="pointsTone"
                :title="pointsTooltip"
                >★ {{ pointsLabel }}/10</span
            >
            <span
                v-else-if="item.classify_status === 'queued'"
                class="rss-badge"
                title="Queued in a Mistral batch job — results arrive with the next refresh"
                >⏳ in batch…</span
            >
            <span
                v-else-if="item.classify_status === 'pending'"
                class="rss-badge"
                title="Waiting for the LLM significance evaluation"
                >⏳ evaluating…</span
            >
            <!-- Judge chip (docs/RSSReader.md §15): which backend judged the
                 article, with the composite confidence on the Jev path. -->
            <span
                v-if="judgeLabel"
                class="rss-badge rss-badge-judge"
                :title="judgeTitle"
                >{{ judgeLabel }}</span
            >
            <span v-if="item.category" class="rss-badge">{{
                item.category
            }}</span>
            <span
                v-if="item.quality"
                class="rss-badge rss-badge-quality"
                :title="`LLM quality rating: ${item.quality}/10`"
                >Q{{ item.quality }}</span
            >
            <span
                v-if="item.penalty_score > 0"
                class="rss-badge rss-badge-penalty"
                :title="penaltyTooltip"
                >−{{ item.penalty_score }}</span
            >
            <span v-if="item.banned" class="rss-badge rss-badge-banned"
                >banned</span
            >
            <span class="rss-badge rss-badge-feed">
                {{ item.feed_name }}
            </span>
            <span v-if="publishedLabel" class="rss-badge">{{
                publishedLabel
            }}</span>
            <span
                v-if="item.classify_status === 'error'"
                class="rss-badge rss-badge-banned"
                :title="item.classify_error || ''"
                >⚠ evaluate failed</span
            >
            <span v-if="item.saved_note_id" class="rss-badge">∼ saved</span>
        </div>
        <div
            v-if="item.structured_summary"
            class="rss-item-digest"
        >
            <div
                v-for="sec in digestSections"
                :key="sec.title"
                class="rss-digest-sec"
            >
                <span class="rss-digest-h">{{ sec.title }}</span>
                <p
                    v-for="(line, i) in sec.lines"
                    :key="i"
                    class="rss-digest-line"
                >
                    {{ line }}
                </p>
            </div>
        </div>
        <p
            v-else-if="item.summary_status === 'queued'"
            class="rss-item-summary rss-summary-pending"
        >
            ⏳ summary queued in a Mistral batch job…
        </p>
        <p
            v-else-if="item.summary_status === 'pending' && pendingSummary"
            class="rss-item-summary rss-summary-pending"
        >
            ⏳ summarizing…
        </p>
        <div class="rss-item-tags" v-if="item.tags && item.tags.length">
            <span v-for="t in item.tags" :key="t" class="rss-badge rss-badge-tag">{{ t }}</span>
        </div>
        <div class="rss-item-actions">
            <button
                class="btn-ghost btn-sm"
                :disabled="busy"
                @click="$emit('open')"
                title="Read the stored article content"
            >
                Read
            </button>
            <button
                class="btn-ghost btn-sm"
                :disabled="busy"
                @click="$emit('save')"
                :title="item.saved_note_id ? 'Already saved as a note' : 'Save this article as a real child note'"
            >
                {{ item.saved_note_id ? "Saved" : "Save as Note" }}
            </button>
            <button
                class="btn-ghost btn-sm"
                :disabled="busy"
                @click="$emit('reclassify')"
                title="Re-run the LLM significance evaluation"
            >
                Re-evaluate
            </button>
            <button
                class="btn-ghost btn-sm"
                :disabled="busy"
                @click="$emit('mark', item.state === 'read' ? 'new' : 'read')"
            >
                {{ item.state === "read" ? "Mark unread" : "Mark read" }}
            </button>
            <button
                class="btn-ghost btn-sm"
                :disabled="busy"
                title="Manually reject this article"
                @click="$emit('mark', 'rejected')"
            >
                Reject
            </button>
        </div>
    </div>
</template>

<script setup>
import { computed } from "vue";
import { judgeChipLabel, judgeChipTitle } from "./decisions.js";
import { headline as itemHeadline, summaryEligible } from "./timeline.js";
import { itemHref } from "./url.js";

const props = defineProps({
    item: { type: Object, required: true },
    busy: { type: Boolean, default: false },
    dimmed: { type: Boolean, default: false },
    // The reader's effective summarize relevance bar (view.summarize_min_points).
    gate: { type: Number, default: 0 },
});

defineEmits(["open", "mark", "reclassify", "save"]);

// --- External link (feed-supplied URL; http(s)-only at the render boundary)
const extHref = computed(() => itemHref(props.item));

// --- Headline: the summarizer's factual anti-clickbait rewrite when stored,
// with the original feed title preserved for provenance.
const headline = computed(() => itemHeadline(props.item));

const headlineTooltip = computed(() => {
    const generated = props.item?.structured_summary?.title;
    if (generated && generated !== props.item?.title) {
        return `LLM-generated factual headline (original: ${props.item?.title || "(untitled)"}) — read the stored article content`;
    }
    return "Read the stored article content";
});

// --- Summarize relevance gate: a below-bar pending article is NOT waiting
// for a summary (it will not get one) — no spinner for it.
const pendingSummary = computed(() => summaryEligible(props.item, props.gate));

// --- Evaluation points ---

const pointsLabel = computed(() =>
    Number(props.item.points ?? 0).toFixed(1),
);

const pointsTone = computed(() => {
    const neg = Number(props.item.negativity ?? 0);
    if (neg > 0.75) return "rss-badge-neg";
    if (neg > 0.25) return "rss-badge-neutral";
    return "rss-badge-pos";
});

const fmtM = (millions) => {
    const n = Number(millions) || 0;
    if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}B`;
    return `${n}M`;
};

const pointsTooltip = computed(() => {
    const it = props.item;
    const lines = [
        `Points ${pointsLabel.value}/10 (10 × weights × evaluation − rule penalties)`,
        `significance ${Number(it.significance ?? 0).toFixed(2)} · relevance ${Number(it.personal_relevance ?? 0).toFixed(2)} · negativity ${Number(it.negativity ?? 0).toFixed(2)}`,
    ];
    const nowD = Number(it.affected_now_direct ?? 0);
    const nowI = Number(it.affected_now_indirect ?? 0);
    const futD = Number(it.affected_future_direct ?? 0);
    const futI = Number(it.affected_future_indirect ?? 0);
    if (nowD || nowI || futD || futI) {
        lines.push(
            `humans affected: now ${fmtM(nowD)} direct / ${fmtM(nowI)} indirect · future ${fmtM(futD)} direct / ${fmtM(futI)} indirect`,
        );
    }
    if (Number(it.penalty_score ?? 0) > 0) {
        lines.push(`rule penalty −${it.penalty_score}`);
    }
    return lines.join("\n");
});

const penaltyTooltip = computed(() => {
    const entries = Array.isArray(props.item.penalty)
        ? props.item.penalty
        : [];
    if (!entries.length) return "penalty points from your rules note";
    return entries
        .map((e) => `${e.phrase}: ${e.points} × ${e.occurrences || 1}`)
        .join("\n");
});

// --- Judge chip (llm | jev · confidence) — decisions.js formats it ---
const judgeLabel = computed(() => judgeChipLabel(props.item));
const judgeTitle = computed(() => judgeChipTitle(props.item));

// --- Structured summary (telegraph F/O/Q digest) ---

const digestSections = computed(() => {
    const s = props.item.structured_summary;
    if (!s) return [];
    return [
        { title: "What changed", lines: s.what_changed || [] },
        { title: "Why", lines: s.why || [] },
        { title: "New implications", lines: s.implications || [] },
    ].filter((sec) => sec.lines.length > 0);
});

const publishedLabel = computed(() => {
    if (!props.item.published_at) return "";
    const d = new Date(props.item.published_at);
    if (Number.isNaN(d.getTime())) return props.item.published_at;
    return d.toLocaleDateString(undefined, {
        year: "numeric",
        month: "short",
        day: "numeric",
    });
});
</script>

<style scoped>
.rss-item {
    border: 1px solid var(--border-color, rgba(127, 127, 127, 0.25));
    border-radius: 3px;
    padding: 0.55rem 0.7rem;
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
    background: var(--raised-bg);
}

.rss-item-dimmed {
    opacity: 0.65;
}

.rss-item-head {
    display: flex;
    gap: 0.4rem;
    align-items: baseline;
}

.rss-item-title {
    flex: 1;
    font-weight: 600;
    font-size: inherit;
    font-family: inherit;
    color: var(--font-color, inherit);
    background: none;
    border: none;
    padding: 0;
    text-align: left;
    cursor: pointer;
}

.rss-ext {
    text-decoration: none;
    color: var(--font-color-secondary);
    font-size: 0.85rem;
    padding: 0 0.2rem;
}

.rss-star {
    padding: 0 0.35rem;
}

.rss-item-badges,
.rss-item-tags {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem;
}

.rss-badge {
    font-size: 0.72rem;
    padding: 0.05rem 0.45rem;
    border-radius: 2px;
    background: rgba(63, 224, 207, 0.1);
    color: var(--font-color-secondary);
    cursor: default;
}

.rss-badge-quality {
    background: rgba(92, 184, 92, 0.18);
}

.rss-badge-points {
    font-weight: 600;
    white-space: pre-line;
}

.rss-badge-judge {
    background: rgba(63, 224, 207, 0.14);
    color: var(--accent-teal, var(--font-color-secondary));
}

.rss-badge-pos {
    background: rgba(92, 184, 92, 0.22);
}

.rss-badge-neutral {
    background: rgba(240, 173, 78, 0.22);
}

.rss-badge-neg {
    background: rgba(217, 83, 79, 0.28);
}

.rss-badge-penalty {
    background: rgba(240, 173, 78, 0.22);
    white-space: pre-line;
}

.rss-badge-banned {
    background: rgba(217, 83, 79, 0.25);
}

.rss-badge-tag {
    background: transparent;
    border: 1px solid var(--border-color, rgba(127, 127, 127, 0.3));
}

.rss-item-summary {
    font-size: 0.88rem;
    margin: 0;
    color: var(--font-color-secondary);
}

.rss-summary-pending {
    font-style: italic;
    opacity: 0.8;
}

/* --- Telegraph F/O/Q digest --- */
.rss-item-digest {
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
    border-left: 2px solid var(--accent-teal);
    padding-left: 0.55rem;
}

.rss-digest-sec {
    display: flex;
    flex-direction: column;
    gap: 0.1rem;
}

.rss-digest-h {
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--accent-teal, var(--font-color-secondary));
}

.rss-digest-line {
    margin: 0;
    font-size: 0.82rem;
    line-height: 1.35;
    color: var(--font-color, inherit);
    white-space: pre-wrap;
}

.rss-item-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    margin-top: 0.15rem;
}
</style>
