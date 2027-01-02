<template>
<!-- ==================== Article viewer ==================== -->
    <div
        class="rss-modal-overlay"
        @click.self="$emit('close')"
    >
        <div class="rss-modal" role="dialog" aria-modal="true">
            <div class="rss-modal-head">
                <h3 class="rss-modal-title">
                    {{ modalHeadline || "(untitled)" }}
                </h3>
                <a
                    v-if="activeHref"
                    class="btn-ghost btn-sm"
                    :href="activeHref"
                    target="_blank"
                    rel="noopener noreferrer"
                    >Original ↗</a
                >
                <button
                    class="btn-ghost btn-sm"
                    @click="$emit('close')"
                >
                    Close
                </button>
            </div>
            <p
                v-if="modalHeadline && modalHeadline !== modalMeta?.title"
                class="rss-modal-original-title"
                title="The feed's original clickbait title — the headline above is the LLM's factual rewrite"
            >
                original: {{ modalMeta?.title }}
            </p>

            <div v-if="modalMeta" class="rss-modal-meta">
                <span class="rss-chip">{{
                    modalMeta.feed_name || "unknown feed"
                }}</span>
                <span v-if="modalMeta.author" class="rss-chip">{{
                    modalMeta.author
                }}</span>
                <span v-if="publishedLabel" class="rss-chip">{{
                    publishedLabel
                }}</span>
                <span
                    v-if="modalMeta.evaluated"
                    class="rss-chip rss-chip-quality"
                    title="LLM evaluation points: 10 × (weights × significance, personal relevance, positivity, humans-affected) − rule penalties"
                    >★ {{ evalPoints }}/10</span
                >
                <span
                    v-if="judgeLabel"
                    class="rss-chip rss-chip-judge"
                    :title="judgeTitle"
                    >{{ judgeLabel }}</span
                >
                <span
                    v-if="modalMeta.evaluated"
                    class="rss-chip"
                    title="Global significance of the event (0.0–1.0)"
                    >significance {{ evalNum("significance") }}</span
                >
                <span
                    v-if="modalMeta.evaluated"
                    class="rss-chip"
                    title="0.0 = positive · 0.5 = neutral · 1.0 = negative for humanity"
                    >negativity {{ evalNum("negativity") }}</span
                >
                <span
                    v-if="modalMeta.evaluated"
                    class="rss-chip"
                    title="How relevant the article is for you (Germany/EU + personal context in the prompt)"
                    >relevance {{ evalNum("personal_relevance") }}</span
                >
                <span
                    v-if="modalMeta.category"
                    class="rss-chip"
                    >{{ modalMeta.category }}</span
                >
                <span
                    v-if="modalMeta.quality"
                    class="rss-chip"
                    :title="`LLM quality rating: ${modalMeta.quality}/10`"
                    >Q{{ modalMeta.quality }}</span
                >
                <span
                    v-if="modalMeta.penalty_score > 0"
                    class="rss-chip rss-chip-penalty"
                    >−{{ modalMeta.penalty_score }}</span
                >
                <span
                    v-if="modalMeta.banned"
                    class="rss-chip rss-chip-warn"
                    >banned</span
                >
            </div>

            <p v-if="evaluatedHumans" class="rss-modal-meta-detail">
                {{ evaluatedHumans }}
            </p>
            <p
                v-if="article && article.classify_error && article.classify_status === 'done'"
                class="rss-modal-meta-detail rss-hint"
            >
                ⚠ evaluation notes: {{ article.classify_error }}
            </p>

            <!-- Jev decisions: the decision model's raw answer distributions
                 (get_item detail only; llm-judged items carry none).
                 docs/RSSReader.md §15. -->
            <details
                v-if="decisionsRows.length"
                class="rss-modal-decisions"
            >
                <summary>
                    Jev decisions ({{ decisionsRows.length }})
                </summary>
                <div
                    v-for="row in decisionsRows"
                    :key="row.id"
                    class="rss-decision-row"
                >
                    <span class="rss-decision-id">{{ row.id }}</span>
                    <span class="rss-decision-text">{{ row.text }}</span>
                </div>
            </details>

            <!-- Telegraph F/O/Q summary — the one and only summary.
                 No digest yet: queue/error states explain what to do. -->
            <div
                v-if="article && article.structured_summary"
                class="rss-modal-digest"
            >
                <div
                    v-for="sec in articleDigest"
                    :key="sec.title"
                    class="rss-modal-digest-sec"
                >
                    <h5>{{ sec.title }}</h5>
                    <p
                        v-for="(line, i) in sec.lines"
                        :key="i"
                        class="rss-modal-digest-line"
                    >
                        {{ line }}
                    </p>
                </div>
            </div>
            <p
                v-else-if="article && article.summary_status === 'pending'"
                class="rss-modal-hint"
            >
                ⏳ Summary queued — it appears here when the
                summarization job finishes.
            </p>
            <p
                v-else-if="article"
                class="rss-modal-hint"
            >
                No summary yet — “Summarize” generates one.
            </p>
            <p
                v-if="article && article.summary_status === 'error'"
                class="rss-modal-hint rss-error"
                :title="article.summary_error || ''"
            >
                ⚠ summarization failed — retry with “Summarize”.
            </p>

            <div class="rss-modal-body">
                <p v-if="loading" class="rss-modal-hint">
                    Loading article content…
                </p>
                <p v-else-if="error" class="rss-error">
                    {{ error }}
                </p>
                <template v-else-if="article">
                    <pre
                        v-if="article.content"
                        class="rss-modal-content"
                        >{{ article.content }}</pre
                    >
                    <p v-else class="rss-modal-hint">
                        No article text was stored for this item<span
                            v-if="activeHref"
                        >
                            —
                            <a
                                :href="activeHref"
                                target="_blank"
                                rel="noopener noreferrer"
                                >open the original</a
                            ></span
                        >.
                    </p>
                    <p
                        v-if="article.content_source === 'feed'"
                        class="rss-modal-hint"
                    >
                        Showing the feed-provided snippet; the full
                        page could not be extracted.
                    </p>
                </template>
            </div>

            <div
                v-if="item"
                class="rss-modal-actions"
            >
                <button
                    class="btn-ghost btn-sm"
                    :disabled="busy"
                    @click="$emit('mark', 'starred')"
                >
                    {{ item.state === "starred" ? "★" : "☆" }}
                    Star
                </button>
                <button
                    class="btn-ghost btn-sm"
                    :disabled="busy"
                    @click="
                        $emit('mark', item.state === 'read' ? 'new' : 'read')
                    "
                >
                    {{
                        item.state === "read"
                            ? "Mark unread"
                            : "Mark read"
                    }}
                </button>
                <button
                    class="btn-ghost btn-sm"
                    :disabled="busy"
                    @click="$emit('save')"
                    :title="
                        item.saved_note_id
                            ? 'Already saved as a note'
                            : 'Save this article as a real child note'
                    "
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
                    :disabled="busy || summarizing"
                    :title="
                        article && article.summary_status === 'done'
                            ? 'Re-run the LLM summarizer on this article'
                            : 'Run the built-in LLM summarizer on this article (telegraph F/O/Q lines)'
                    "
                    @click="$emit('summarize')"
                >
                    {{ summarizing ? "Summarizing…" : "Summarize" }}
                </button>
            </div>
        </div>
    </div>
</template>

<script setup>
import { computed } from "vue";
import {
    decisionRows,
    judgeChipLabel,
    judgeChipTitle,
} from "./decisions.js";
import {
    digestSections,
    evaluationHumansLine,
    formatEval,
    formatPoints,
    headline as itemHeadline,
    publishedLabel as formatPublished,
} from "./timeline.js";
import { itemHref } from "./url.js";

const props = defineProps({
    item: { type: Object, default: null },
    article: { type: Object, default: null },
    loading: { type: Boolean, default: false },
    error: { type: String, default: "" },
    busy: { type: Boolean, default: false },
    summarizing: { type: Boolean, default: false },
});

defineEmits(["close", "mark", "reclassify", "save", "summarize"]);

// Feed-supplied links cross the same http(s)-only trust boundary as cards.
const activeHref = computed(() => itemHref(props.item));

// Article detail once loaded; falls back to the live list item while loading.
const modalMeta = computed(() => props.article ?? props.item);
const modalHeadline = computed(() => itemHeadline(modalMeta.value));
const publishedLabel = computed(() =>
    formatPublished(modalMeta.value?.published_at),
);
const evalPoints = computed(() => formatPoints(modalMeta.value));
const evalNum = (field) => formatEval(modalMeta.value, field);
const evaluatedHumans = computed(() =>
    evaluationHumansLine(modalMeta.value),
);
// Judge chip + Jev decisions (decisions.js formats both; decisions exist
// only on the loaded get_item detail of jev-judged articles).
const judgeLabel = computed(() => judgeChipLabel(modalMeta.value));
const judgeTitle = computed(() => judgeChipTitle(modalMeta.value));
const decisionsRows = computed(() =>
    decisionRows(props.article?.decisions),
);
const articleDigest = computed(() =>
    digestSections(props.article?.structured_summary),
);
</script>

<style scoped src="./RssNoteType.css"></style>
