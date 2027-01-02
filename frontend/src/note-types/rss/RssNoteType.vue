<template>
    <div class="rss-reader">
        <!-- Feedback lines + evaluation progress bar: shared by the viewer
             and the editor (settings-triggered runs show in edit mode too). -->
        <p v-if="actionError" class="rss-error">
            {{ actionError }}
        </p>
        <p v-if="actionInfo" class="rss-info">
            {{ actionInfo }}
        </p>

        <div
            v-if="evalProgress"
            class="rss-progressbar"
            :title="`${progressStageLabel} running: ${evalProgress.done} of ${evalProgress.total} articles done`"
        >
            <div class="rss-progressfill" :style="{ width: progressPct + '%' }"></div>
            <span class="rss-progresstext"
                >{{ evalProgress.stage === "summarize" ? "✎" : "⚡" }}
                {{ progressStageLabel }}
                {{ evalProgress.done }}/{{ evalProgress.total }}</span
            >
        </div>

        <!-- Mistral batch state: replaces the live progress bar in batch
             mode (results arrive with the next refresh, not per item). -->
        <p
            v-for="b in batchJobs"
            :key="b.kind"
            class="rss-info rss-batchline"
            :title="`${b.model} · submitted ${b.created_at} UTC · Mistral Batch API (50 % discount, results with the next refresh)`"
        >
            ⏳ Mistral batch · {{ batchKindLabel(b.kind) }}:
            {{ batchStatusLabel(b.status) }} · {{ b.queued }} article(s)
            queued
        </p>

        <!-- ==================== Viewer ==================== -->
        <template v-if="!editing">
            <div class="rss-toolbar">
                <div class="rss-toolbar-group">
                    <button
                        class="btn-ghost btn-sm"
                        :disabled="refreshing"
                        @click="refreshNow"
                    >
                        {{ refreshing ? "Refreshing…" : "Refresh feeds" }}
                    </button>
                    <button
                        class="btn-ghost btn-sm"
                        :disabled="busy"
                        @click="reapplyRules"
                    >
                        Reapply rules
                    </button>
                </div>
                <div v-if="view" class="rss-toolbar-group rss-filters">
                    <select v-model="sortMode" class="rss-select" title="Timeline ordering">
                        <option value="unread">Unread first · ★ points</option>
                        <option value="score">★ Best points</option>
                        <option value="new">Newest first</option>
                        <option value="old">Oldest first</option>
                    </select>
                    <select v-model="stateFilter" class="rss-select">
                        <option value="all">All states</option>
                        <option value="new">Unread</option>
                        <option value="read">Read</option>
                        <option value="starred">Starred</option>
                    </select>
                    <select
                        v-if="view.feeds && view.feeds.length > 1"
                        v-model="feedFilter"
                        class="rss-select"
                    >
                        <option value="0">All feeds</option>
                        <option v-for="f in view.feeds" :key="f.id" :value="f.id">
                            {{ f.name || f.url }}
                        </option>
                    </select>
                    <button
                        class="btn-ghost btn-sm"
                        @click="showRejected = !showRejected"
                    >
                        {{
                            showRejected
                                ? "Hide rejected"
                                : `Rejected (${view.counts?.rejected ?? 0})`
                        }}
                    </button>
                </div>
            </div>

            <p v-if="view && view.counts && (view.counts.unevaluated ?? 0) > 0" class="rss-info">
                {{ view.counts.unevaluated }} article(s) have no evaluation yet — evaluate them from Settings.
            </p>
            <p
                v-if="view && view.counts && (view.counts.unsummarized ?? 0) > 0"
                class="rss-info"
            >
                {{ view.counts.unsummarized }} article(s) have no summary yet — summarize them from Settings.
            </p>

            <div v-if="view" class="rss-meta">
                <span
                    v-if="view.rules_warning"
                    class="rss-chip rss-chip-warn"
                    :title="view.rules_warning"
                >
                    ⚠ rules body has unparsable lines
                </span>
                <span
                    v-if="view.prompt"
                    class="rss-chip"
                    :title="
                        view.prompt.default
                            ? 'No RSS Prompt note in scope — add a child note of type RSS Prompt to customize the evaluation. Using the built-in default significance-evaluation prompt.'
                            : 'The evaluation prompt is defined by the RSS Prompt note in scope.'
                    "
                >
                    {{
                        view.prompt.default
                            ? "🧠 default prompt"
                            : `🧠 prompt: ${view.prompt.title}`
                    }}
                </span>
                <span v-else class="rss-chip rss-chip-warn">
                    ⚠ no prompt in scope
                </span>
                <span
                    v-if="view.counts"
                    class="rss-chip"
                    :title="`${view.counts.total} fetched · ${view.counts.pending_classify} awaiting evaluation · ${view.counts.queued_classify ?? 0} in batch · ${view.counts.pending_summarize} awaiting summary`"
                >
                    {{ view.counts.total }} articles ·
                    {{ view.counts.pending_classify }} evaluating<template v-if="view.counts.queued_classify"
                        > · {{ view.counts.queued_classify }} in batch</template
                    ><template v-if="view.counts.pending_summarize"
                        > · {{ view.counts.pending_summarize }} summarizing</template
                    >
                </span>
            </div>

            <div v-if="view && view.feeds.length" class="rss-feeds">
                <span
                    v-for="f in view.feeds"
                    :key="f.id"
                    class="rss-chip"
                    :class="feedChipClass(f)"
                    :title="feedChipTitle(f)"
                >
                    {{
                        (f.enabled ? "" : "⏸ ") +
                        (f.name || f.url) +
                        (f.new_count ? ` (${f.new_count})` : "")
                    }}
                </span>
            </div>

            <div v-if="!view || !view.items.length" class="rss-empty">
                No articles{{ refreshing ? " yet — fetching…" : "" }}. Hit
                “Refresh feeds”, then check back. Feeds are managed in edit
                mode.
            </div>

            <div v-else class="rss-items">
                <RssItemCard
                    v-for="item in displayItems"
                    :key="item.id"
                    :item="item"
                    :busy="busy"
                    :gate="summarizeGate"
                    @open="openArticle(item)"
                    @mark="set_item_state(item, $event)"
                    @reclassify="reclassify(item)"
                    @save="saveAsNote(item)"
                />
            </div>

            <details v-if="showRejected && view && view.rejected.length" class="rss-rejected">
                <summary>
                    Rejected articles ({{ view.counts?.rejected ?? 0 }}) —
                    ban words / penalty threshold / below min_points
                </summary>
                <div class="rss-items">
                    <RssItemCard
                        v-for="item in view.rejected"
                        :key="item.id"
                        :item="item"
                        :busy="busy"
                        :gate="summarizeGate"
                        dimmed
                        @open="openArticle(item)"
                        @mark="set_item_state(item, $event)"
                        @reclassify="reclassify(item)"
                        @save="saveAsNote(item)"
                    />
                </div>
            </details>

            <!-- ==================== Article viewer ==================== -->
            <RssArticleModal
                v-if="activeItemId"
                :item="activeItem"
                :article="article"
                :loading="articleLoading"
                :error="articleError"
                :busy="busy"
                :summarizing="summarizing"
                @close="closeArticle"
                @mark="set_item_state(activeItem, $event)"
                @reclassify="reclassify(activeItem)"
                @save="saveAsNote(activeItem)"
                @summarize="summarizeArticle(activeItem)"
            />
        </template>

        <!-- ==================== Editor ==================== -->
        <template v-else>
            <div class="rss-editor">
                <div class="rss-editor-section">
                    <h4>Feeds ({{ localConfig.feeds.length }})</h4>
                    <p class="rss-hint">
                        One RSS/Atom URL per feed. The feed's display name is
                        taken from your entry (or the feed's own title when
                        left empty).
                    </p>
                    <div
                        v-for="(feed, idx) in localConfig.feeds"
                        :key="idx"
                        class="rss-feed-row"
                    >
                        <input
                            v-model="feed.url"
                            class="rss-input rss-input-url"
                            type="url"
                            placeholder="https://example.com/feed.xml"
                        />
                        <span
                            v-if="isInsecureFeedURL(feed.url)"
                            class="rss-feed-warn"
                            title="Plain http: the feed has no transport integrity — anyone between you and the feed server can rewrite its contents (article text, links, everything). Prefer the https:// URL if the site offers one."
                        >
                            ⚠ http
                        </span>
                        <input
                            v-model="feed.name"
                            class="rss-input rss-input-name"
                            type="text"
                            placeholder="Name (optional)"
                        />
                        <label class="rss-check">
                            <input v-model="feed.enabled" type="checkbox" />
                            enabled
                        </label>
                        <button
                            class="btn-ghost btn-sm"
                            @click="removeFeed(idx)"
                        >
                            ×
                        </button>
                    </div>
                    <button class="btn-ghost btn-sm" @click="addFeed">
                        + Add feed
                    </button>
                </div>

                <div class="rss-editor-section">
                    <h4>Rules (ban words, penalties &amp; points)</h4>
                    <p class="rss-hint">
                        Typed directly in this note's body — after saving the
                        body, press “Reapply rules” to re-score old articles
                        (new articles pick them up automatically). Penalty
                        points subtract from the LLM evaluation points
                        (★ shown on each card). Format:
                    </p>
                    <pre class="rss-hint rss-hint-code">ban: crypto giveaway
press release: 6
webinar: 2
wonderful deep dive: -3
threshold: 8
min_points: 2
weights: significance=0.5, relevance=0.25, positivity=0.15, humans=0.10</pre>
                    <p class="rss-hint">
                        <strong>threshold</strong> rejects articles whose rule
                        penalties reach it (0 = off) ·
                        <strong>min_points</strong> rejects LLM-evaluated
                        articles scoring below it (0 = off) ·
                        <strong>weights</strong> shape how significance,
                        personal relevance, positivity, and humans-affected
                        combine into the 0–10 points.
                    </p>
                </div>

                <div class="rss-editor-section">
                    <h4>Settings</h4>
                    <div class="rss-settings-grid">
                        <label>
                            Refresh interval (minutes)
                            <input
                                v-model.number="localConfig.interval_minutes"
                                class="rss-input"
                                type="number"
                                min="15"
                                step="5"
                            />
                        </label>
                        <label>
                            Reject threshold (penalty points)
                            <input
                                v-model.number="localConfig.reject_threshold"
                                class="rss-input"
                                type="number"
                                min="0"
                                step="1"
                            />
                        </label>
                        <label>
                            Max items kept per feed
                            <input
                                v-model.number="localConfig.max_items_per_feed"
                                class="rss-input"
                                type="number"
                                min="10"
                                step="10"
                            />
                        </label>
                        <label>
                            Retention (days)
                            <input
                                v-model.number="localConfig.retention_days"
                                class="rss-input"
                                type="number"
                                min="7"
                                step="1"
                            />
                        </label>
                        <label class="rss-check">
                            <input
                                v-model="localConfig.auto_classify"
                                type="checkbox"
                            />
                            Process new articles with the LLM (evaluate &amp; summarize)
                        </label>
                        <label class="rss-check">
                            <input
                                v-model="localConfig.use_batch"
                                type="checkbox"
                            />
                            Mistral Batch API (50&nbsp;% cheaper — results in
                            ~15–45&nbsp;min)
                        </label>
                        <p class="rss-hint">
                            Batch runs when the evaluation/summary usages are
                            bound to the Mistral provider (LLM Inferencer
                            note); other providers always call directly.
                        </p>
                        <label class="rss-check">
                            <input
                                v-model="localConfig.fetch_full_content"
                                type="checkbox"
                            />
                            Fetch full content when feeds give only snippets
                        </label>
                    </div>
                    <p class="rss-hint">
                        Evaluation prompt: place a note of type
                        <strong>RSS Prompt</strong> inside (or above) this
                        reader — its body is the prompt.
                    </p>
                </div>

                <div class="rss-editor-section">
                    <h4>LLM evaluation &amp; summaries</h4>
                    <p class="rss-hint">
                        The reader processes every article with the LLM in two
                        passes: the <strong>evaluation</strong> (significance,
                        negativity, personal relevance, humans affected → ★
                        points) and a separate <strong>summarizer</strong>
                        pass (telegraph-style F:/O:/Q: lines — what changed,
                        why, implications — shown on each card). Both actions
                        schedule a background job — progress appears as the ⚡
                        bar, results flow in automatically.
                    </p>
                    <div class="rss-eval-actions">
                        <button
                            class="btn-ghost btn-sm"
                            :disabled="busy || refreshing || !unevaluatedCount"
                            title="Queue only articles that have no evaluation yet; existing scores are kept"
                            @click="evaluateMissing"
                        >
                            Evaluate missing{{ unevaluatedCount ? ` (${unevaluatedCount})` : "" }}
                        </button>
                        <button
                            class="btn-ghost btn-sm"
                            :disabled="busy || refreshing || !unsummarizedCount"
                            title="Queue only articles that have no summary yet; existing summaries are kept"
                            @click="summarizeMissing"
                        >
                            Summarize missing{{ unsummarizedCount ? ` (${unsummarizedCount})` : "" }}
                        </button>
                        <button
                            class="btn-ghost btn-sm"
                            :disabled="busy || refreshing"
                            title="Re-run the LLM evaluation on every article (overwrites existing scores)"
                            @click="reclassifyAll"
                        >
                            Re-evaluate ALL…
                        </button>
                    </div>
                    <!-- Read-only effective scoring (view.scoring,
                         docs/RSSReader.md §15.7) — editing stays in the note
                         body rules and the llm_inferencer note's jev block. -->
                    <p
                        v-if="scoringLine"
                        class="rss-hint rss-scoring-line"
                    >
                        Judge: {{ scoringLine.judge }} (requested:
                        {{ scoringLine.requested }}) · formula:
                        <code>{{ scoringLine.formula }}</code
                        ><template v-if="scoringLine.jev"
                            > · Jev: {{ scoringLine.jev }}</template
                        >
                    </p>
                    <p
                        v-if="scoringLine && scoringLine.warning"
                        class="rss-hint rss-scoring-warn"
                    >
                        {{ scoringLine.warning }}
                    </p>
                    <p class="rss-hint">
                        ⚠️ Re-evaluate ALL re-runs the LLM on every article
                        ({{ view?.counts?.total ?? 0 }}), overwriting existing
                        scores — one LLM call per article. Evaluate missing
                        only queues the {{ unevaluatedCount }} article(s)
                        without an evaluation; Summarize missing only queues
                        the {{ unsummarizedCount }} article(s) without a
                        summary (also one LLM call per article — they do not
                        touch each other's results).
                    </p>
                    <p class="rss-hint">
                        Summaries only run on relevant articles: an article
                        needs {{ summarizeGate }} ranking points or more
                        (tune with a <code>summarize_min_points:</code> line
                        in this note's body; 0 summarizes everything). The
                        per-article “Summarize” button ignores the bar.
                    </p>
                </div>
            </div>
        </template>
    </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { fetchNote, pluginActionV2 } from "../../api.js";
import { onJobChanged, onPluginProgress } from "../../liveEvents.js";
import { scoringSummary } from "./decisions.js";
import { filterItems, sortItems } from "./timeline.js";
import RssItemCard from "./RssItemCard.vue";
import RssArticleModal from "./RssArticleModal.vue";
import { isInsecureFeedURL } from "./url.js";
import { useRssArticle } from "./useRssArticle.js";

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
});

const emit = defineEmits(["selectNote", "update:customData"]);

// --- Viewer state ---
const refreshing = ref(false);
const busy = ref(false);
const actionError = ref("");
const actionInfo = ref("");
const stateFilter = ref("all");
const feedFilter = ref(0);
const sortMode = ref("unread"); // unread | score | new | old
const showRejected = ref(false);
const view = ref(null);

// In-flight Mistral batch jobs (view.batch) — the batch-mode stand-in for
// the per-article progress bar, which cannot exist there.
const batchJobs = computed(() => view.value?.batch ?? []);
const batchKindLabel = (kind) => (kind === "summarize" ? "summarize" : "evaluate");
const batchStatusLabel = (status) =>
    status === "SUCCESS"
        ? "finished — applying with next refresh"
        : status && status !== "submitted"
          ? status.toLowerCase()
          : "submitted";

// Hydrate the view from the uiSchema prop (the parent routes plugin.view
// into it) — re-sync whenever it changes after a note re-fetch.
watch(
    () => props.uiSchema,
    (v) => {
        if (v && (v.items !== undefined || v.feeds !== undefined)) {
            view.value = v;
        }
    },
    { immediate: true },
);

const filteredItems = computed(() =>
    filterItems(view.value?.items, {
        state: stateFilter.value,
        feedId: feedFilter.value,
    }),
);

// The backend orders by date; the ranking/unread ordering is applied here so
// the sort mode is instantly switchable without a re-fetch. Default: unread
// articles first (everything not state "read"), ranked by points, then
// newest.
const displayItems = computed(() => sortItems(filteredItems.value, sortMode.value));

// --- Article viewer workflow ---
const {
    activeItemId,
    article,
    articleLoading,
    articleError,
    activeItem,
    summarizing,
    openArticle,
    closeArticle,
    summarizeArticle,
    set_item_state,
    reclassify,
    saveAsNote,
} = useRssArticle({
    token: computed(() => props.token),
    noteId: () => props.note?.id,
    view,
    actionError,
    actionInfo,
    runAction: (...args) => runAction(...args),
    refreshView: () => refreshView(),
    pluginActionV2,
    onSelectNote: (id) => emit("selectNote", id),
});

// The reader's effective summarize relevance bar (`summarize_min_points:`
// body rule; 0 = gate off). Drives the card's pending-summary spinner.
const summarizeGate = computed(() => Number(view.value?.summarize_min_points ?? 0));

// Read-only effective scoring line for the settings (view.scoring,
// docs/RSSReader.md §15.7) — editing stays in the note body rules and the
// llm_inferencer note's jev block per project convention.
const scoringLine = computed(() => scoringSummary(view.value?.scoring));

// Keep Escape handling here so edit-mode switches preserve the existing
// listener lifecycle rather than tying it to the modal child's mount state.
function onArticleKeydown(e) {
    if (e.key === "Escape") closeArticle();
}
watch(activeItemId, (id) => {
    if (id) window.addEventListener("keydown", onArticleKeydown);
    else window.removeEventListener("keydown", onArticleKeydown);
});
onBeforeUnmount(() =>
    window.removeEventListener("keydown", onArticleKeydown),
);

// --- Editor state (config channel) ---
const defaultConfig = () => ({
    feeds: [],
    interval_minutes: 60,
    auto_classify: true,
    fetch_full_content: true,
    max_items_per_feed: 100,
    retention_days: 90,
    reject_threshold: 5,
    use_batch: true,
});

const localConfig = ref(defaultConfig());
let hydrating = false;

function hydrateConfig() {
    hydrating = true;
    const raw = props.customData;
    localConfig.value = {
        feeds: Array.isArray(raw?.feeds)
            ? raw.feeds.map((f) => ({
                  url: f.url || "",
                  name: f.name || "",
                  enabled: f.enabled !== false,
              }))
            : [],
        interval_minutes: Number(raw?.interval_minutes) || 60,
        auto_classify: raw ? !!raw.auto_classify : true,
        fetch_full_content: raw ? !!raw.fetch_full_content : true,
        use_batch: raw ? raw.use_batch !== false : true,
        max_items_per_feed: Number(raw?.max_items_per_feed) || 100,
        retention_days: Number(raw?.retention_days) || 90,
        reject_threshold: Number(raw?.reject_threshold) || 5,
    };
    hydrating = false;
}

watch(() => props.note?.id, hydrateConfig, { immediate: true });

watch(
    localConfig,
    (val) => {
        if (hydrating) return;
        emit("update:customData", JSON.parse(JSON.stringify(val)));
    },
    { deep: true },
);

function addFeed() {
    localConfig.value.feeds.push({ url: "", name: "", enabled: true });
}

function removeFeed(idx) {
    localConfig.value.feeds.splice(idx, 1);
}

// --- Actions ---

async function runAction(actionID, params, { info = "" } = {}) {
    busy.value = true;
    actionError.value = "";
    actionInfo.value = info;
    try {
        const { pluginActionV2 } = await import("../../api.js");
        return await pluginActionV2(props.token, props.note.id, actionID, params);
    } catch (e) {
        actionError.value = e?.message || String(e);
        return null;
    } finally {
        busy.value = false;
    }
}

async function refreshView() {
    try {
        const fresh = await fetchNote(props.token, props.note.id);
        const v = fresh?.plugin?.view;
        if (v && (v.items !== undefined || v.feeds !== undefined)) {
            view.value = v;
        }
    } catch {
        /* transient fetch problems surface on the next interaction */
    }
}

// --- Job/progress-driven UI renewal ---
//
// Evaluation runs inside the rss/refresh_feeds job (cron or enqueued by the
// Refresh / Re-evaluate-all actions). The server broadcasts every run
// lifecycle event over the ws ("jobs.changed"), so the view renews exactly
// when the job finishes. While the evaluation drain is running, the plugin
// additionally streams per-item progress ("plugin.progress" live messages,
// {note_id, done, total, finished}) — rendered as the progress bar below.

const evalProgress = ref(null); // { stage, done, total } while a drain runs
const progressPct = computed(() => {
    const p = evalProgress.value;
    if (!p || !p.total) return 0;
    return Math.min(100, Math.round((p.done / p.total) * 100));
});
const progressStageLabel = computed(() =>
    evalProgress.value?.stage === "summarize"
        ? "Summarizing"
        : "Evaluating",
);

// Waiting state for in-flight work (feeds fetching, articles being
// evaluated/summarized). Purely event-driven: job events and the per-article
// drain progress reload the view and settle the spinner the moment the
// pending queues drain; a watchdog timer bounds the wait. No polling — the
// live event bus guarantees delivery.
let waitWatchdogTimer = 0;

function clearWaitWatchdog() {
    if (waitWatchdogTimer) {
        window.clearTimeout(waitWatchdogTimer);
        waitWatchdogTimer = 0;
    }
}

function stopWaiting(info = "") {
    clearWaitWatchdog();
    refreshing.value = false;
    evalProgress.value = null;
    if (info) {
        actionInfo.value = info;
    }
}

function startWaiting(info) {
    if (info) actionInfo.value = info;
    refreshing.value = true;
    clearWaitWatchdog();
    // 12 min — comfortably above the job's own 10-minute bound, so the
    // wait can never spin "indefinitely"; events settle it early.
    waitWatchdogTimer = window.setTimeout(() => {
        settleIfDrained(true);
    }, 12 * 60 * 1000);
}

// Settle the working state when nothing is left to evaluate or summarize;
// called after every event-driven view reload. `capped` (the watchdog
// fired) keeps the results but stops spinning with an honest note.
function settleIfDrained(capped = false) {
    const pending = (view.value?.counts?.pending_classify ?? 0) +
        (view.value?.counts?.pending_summarize ?? 0);
    if (pending === 0) {
        stopWaiting();
        actionInfo.value = "";
    } else if (capped) {
        stopWaiting(
            "Evaluation still running in the background — Re-evaluate all keeps its results",
        );
    }
}

// Event subscriptions for this reader's jobs and evaluation progress
// (mounted only while the component lives — no dangling subscriptions).
function onRssJobChanged(msg) {
    const job = msg.job;
    if (!job || job.plugin_id !== "rss" || job.job_name !== "refresh_feeds") {
        return;
    }
    if (job.status === "done") {
        // Single source of truth: view reload when the job finished; if the
        // queues drained, the spinner clears right here.
        refreshView().then(() => settleIfDrained());
    } else if (job.status === "errored" || job.status === "cancelled") {
        stopWaiting();
        actionError.value = job.error || `refresh job ${job.status}`;
        refreshView();
    } else if (job.status === "running" || job.status === "planned") {
        refreshing.value = true;
        refreshView();
    }
}

// Per-item progress stream from the drains (rss plugin.progress messages):
// the evaluation and summarization drains report
// {note_id, stage: "evaluate"|"summarize", done, total, finished} after every
// article, so the bar advances in real time without any polling.
function onProgressMessage(progress) {
    if (!progress || progress.plugin_id !== "rss") return;
    let data = progress.data;
    if (typeof data === "string") {
        try {
            data = JSON.parse(data);
        } catch {
            return;
        }
    }
    if (!data || Number(data.note_id) !== Number(props.note?.id)) return;
    if (!data.finished && Number(data.total) > 0) {
        refreshing.value = true;
        evalProgress.value = {
            stage: data.stage || "evaluate",
            done: Number(data.done) || 0,
            total: Number(data.total),
        };
        return;
    }
    // A drain finished for this reader: fold the bar away, fetch the
    // freshly processed items and settle the spinner when the queues
    // drained (another stage may follow in the same job — the job-done
    // event is the final settle).
    if (evalProgress.value || refreshing.value) {
        evalProgress.value = null;
        refreshView().then(() => settleIfDrained());
    }
}

const liveOffs = [];

onMounted(() => {
    liveOffs.push(onJobChanged(onRssJobChanged));
    liveOffs.push(onPluginProgress("rss", onProgressMessage));
});
onBeforeUnmount(() => {
    while (liveOffs.length) {
        liveOffs.pop()();
    }
    stopWaiting();
});

async function refreshNow() {
    const res = await runAction("refresh", {}, { info: "Refresh scheduled…" });
    if (!res) return;
    startWaiting("Refreshing feeds…");
}

async function reapplyRules() {
    const res = await runAction("reapply_rules", {});
    if (!res) return;
    actionInfo.value = `Rules reapplied: ${res.applied ?? 0} scored, ${res.rejected ?? 0} rejected (penalty threshold ${res.threshold ?? "?"} · min_points ${res.min_points ?? "?"})`;
    await refreshView();
}

// Number of articles without an evaluation (done-legacy, pending, errored)
// — the target of the settings' "Evaluate missing" button.
const unevaluatedCount = computed(() => view.value?.counts?.unevaluated ?? 0);

// Number of articles without a summary (legacy '', pending, errored) — the
// target of the settings' "Summarize missing" button.
const unsummarizedCount = computed(
    () => view.value?.counts?.unsummarized ?? 0,
);

// Entering edit mode: make sure the counts are loaded (the settings buttons
// display and confirm against them).
watch(
    () => props.editing,
    (editing) => {
        if (editing && !view.value) refreshView();
    },
);

// Evaluate missing: fills the gaps — only articles without an evaluation are
// queued; existing scores are kept. Ask first: every article is one LLM call.
async function evaluateMissing() {
    const n = unevaluatedCount.value;
    if (!n) {
        actionInfo.value = "Every article already has an evaluation.";
        return;
    }
    if (
        !window.confirm(
            `Run the LLM evaluation on the ${n} article(s) that have no evaluation yet? Each article is one LLM call; the evaluation runs as a background job.`,
        )
    ) {
        return;
    }
    const res = await runAction("evaluate_missing", {}, {
        info: "Queuing evaluation…",
    });
    if (!res) return;
    startWaiting(`Evaluating ${res.reset ?? 0} article(s)…`);
}

// Summarize missing: fills the gaps — only articles without a stored summary
// are queued; existing summaries are kept. Ask first: one LLM call each.
async function summarizeMissing() {
    const n = unsummarizedCount.value;
    if (!n) {
        actionInfo.value = "Every article already has a summary.";
        return;
    }
    if (
        !window.confirm(
            `Run the LLM summarizer on the ${n} article(s) that have no summary yet? Each article is one LLM call; the summarization runs as a background job.`,
        )
    ) {
        return;
    }
    const res = await runAction("summarize_missing", {}, {
        info: "Queuing summarization…",
    });
    if (!res) return;
    const skipped = Number(res.skipped_below_gate ?? 0);
    startWaiting(
        `Summarizing ${res.reset ?? 0} article(s)…` +
            (skipped ? ` ${skipped} below the ${res.summarize_min_points ?? "?"}-point summarize bar skipped.` : ""),
    );
}

// Re-evaluate ALL: full re-run over every article — overwrites existing
// scores and costs one LLM call per article, hence the warning confirm.
async function reclassifyAll() {
    const total = view.value?.counts?.total ?? 0;
    if (
        !window.confirm(
            `⚠️ Re-run the LLM evaluation on ALL ${total} articles of this reader?\nThis overwrites every existing score (significance, points, tags, …) and costs one LLM call per article. The evaluation runs as a background job.`,
        )
    ) {
        return;
    }
    const res = await runAction("reclassify_all", {}, {
        info: "Queuing re-evaluation…",
    });
    if (!res) return;
    startWaiting(`Re-evaluating ${res.reset ?? 0} articles…`);
}

function feedChipClass(f) {
    return {
        "rss-chip-feed-error": f.last_status === "error",
        "rss-chip-feed-off": !f.enabled,
    };
}

function feedChipTitle(f) {
    const status = !f.enabled ? "disabled" : f.last_status || "never fetched";
    let out = `${f.url}\nlast status: ${status}` + (f.last_error ? `\nerror: ${f.last_error}` : "");
    if (isInsecureFeedURL(f.url)) {
        out += "\n⚠ unencrypted http feed — its contents can be tampered with in transit";
    }
    return out;
}
</script>

<style scoped src="./RssNoteType.css"></style>
