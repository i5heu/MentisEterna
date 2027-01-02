<template>
    <div class="infx">
        <!-- ==================== Viewer ==================== -->
        <template v-if="!editing">
            <div class="infx-header">
                <span class="infx-badge infx-badge-provider">{{
                    view?.provider_label || providerLabel(draft.provider)
                }}</span>
                <span
                    class="infx-badge"
                    :class="keySet ? 'infx-badge-ok' : 'infx-badge-warn'"
                >
                    {{ keySet ? "API key stored" : "No API key stored" }}
                </span>
                <span
                    class="infx-badge infx-badge-solo"
                    title="Only one LLM Inferencer note can exist per app — it applies to the whole note tree"
                >
                    unique · applies app-wide
                </span>
                <span v-if="effectiveBaseURL" class="infx-base-url mono">{{
                    effectiveBaseURL
                }}</span>
            </div>
            <p v-if="verdict" class="infx-help">
                {{ verdict }}
            </p>

            <table class="infx-table">
                <thead>
                    <tr>
                        <th>Tier</th>
                        <th>Model</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="t in tierRows" :key="t.tier">
                        <td class="infx-tier-name">
                            {{ t.tier }}
                            <span
                                v-if="draft.default_tier === t.tier"
                                class="infx-tag"
                                >default</span
                            >
                        </td>
                        <td class="mono">
                            {{ t.model || "—" }}
                            <span v-if="t.base_url" class="infx-muted">
                                ({{ t.base_url }})</span
                            >
                        </td>
                    </tr>
                    <tr v-if="tierRows.length === 0">
                        <td colspan="2" class="infx-muted">
                            No models configured yet.
                        </td>
                    </tr>
                </tbody>
            </table>

            <h4 class="infx-sub">Usage mappings</h4>
            <table class="infx-table">
                <thead>
                    <tr>
                        <th>Usage</th>
                        <th>This note</th>
                        <th>Resolves to</th>
                        <th>System default (config.toml)</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="u in usageRows" :key="u.id">
                        <td>
                            {{ u.label }}
                            <span
                                class="infx-tag"
                                :class="u.wired ? 'infx-tag-ok' : 'infx-tag-mut'"
                                >{{ u.wired ? "active" : "pending wiring" }}</span
                            >
                        </td>
                        <td class="mono" :class="{ 'infx-incomplete': u.incomplete }">
                            {{ u.bindLabel }}
                        </td>
                        <td class="mono">
                            {{ u.model }}
                            <span class="infx-muted">({{ u.source }})</span>
                        </td>
                        <td class="mono infx-muted">{{ u.sysText }}</td>
                    </tr>
                </tbody>
            </table>

            <h4 class="infx-sub">
                Usage statistics
                <button
                    class="btn-ghost btn-sm infx-sub-btn infx-danger"
                    :disabled="busy || !statsHas"
                    title="Delete every recorded LLM call statistic — all usages, local and remote. Irreversible"
                    @click="clearStats"
                >
                    Clear statistics
                </button>
            </h4>
            <p class="infx-help">
                Every LLM chat call in the app is recorded here: which usage
                (feature) fired it, how many tokens the serving backend
                reported, where it was routed — remotely through this note's
                provider or locally on the config.toml system — and how
                fast it answered. Raw rows are kept for
                {{ statsRetentionDays }} days.
            </p>

            <div v-if="statsHas" class="infx-stats-strip">
                <div class="infx-stat">
                    <span class="infx-stat-n mono">{{ fmtNum(statsTotalCalls) }}</span>
                    <span class="infx-stat-l">
                        calls
                        <span v-if="statsView.totals.errors" class="infx-err-inline">
                            ({{ fmtNum(statsView.totals.errors) }} failed)</span
                        >
                    </span>
                </div>
                <div class="infx-stat">
                    <span class="infx-stat-n mono">{{ fmtTokens(statsTotalTokens) }}</span>
                    <span class="infx-stat-l">tokens total</span>
                </div>
                <div class="infx-stat">
                    <span class="infx-stat-n mono">{{ fmtTokens(statsView.totals.prompt_tokens) }}</span>
                    <span class="infx-stat-l">prompt</span>
                </div>
                <div class="infx-stat">
                    <span class="infx-stat-n mono">{{
                        fmtTokens(statsView.totals.completion_tokens)
                    }}</span>
                    <span class="infx-stat-l">completion</span>
                </div>
                <div class="infx-split">
                    <span class="infx-badge infx-badge-provider"
                        >Remote {{ fmtNum(statsView.remote.calls) }} calls ·
                        {{ fmtTokens(statsView.remote.total_tokens) }} tokens
                        <template v-if="remoteTokenShare">({{ remoteTokenShare }} of tokens)</template>
                    </span>
                    <span class="infx-badge infx-badge-ok"
                        >Local {{ fmtNum(statsView.local.calls) }} calls ·
                        {{ fmtTokens(statsView.local.total_tokens) }} tokens
                        <template v-if="localTokenShare">({{ localTokenShare }} of tokens)</template>
                    </span>
                </div>
            </div>
            <p v-else class="infx-help infx-muted">
                No LLM calls recorded yet — token usage, routing, and
                latency per app feature show up here as calls happen.
            </p>

            <table v-if="statsView && statsRows.length" class="infx-table">
                <thead>
                    <tr>
                        <th>Usage</th>
                        <th>Routed</th>
                        <th>Model</th>
                        <th>Calls</th>
                        <th>Tokens in / out</th>
                        <th>Total</th>
                        <th>Ø time</th>
                        <th>Last used</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="r in statsRows" :key="r.key">
                        <td>
                            {{ r.label }}
                            <span
                                v-if="r.errors"
                                class="infx-tag infx-tag-err"
                                :title="'failed calls recorded for this row'"
                                >{{ fmtNum(r.errors) }} ✕</span
                            >
                        </td>
                        <td>
                            <span
                                class="infx-badge"
                                :class="
                                    r.routing === 'remote'
                                        ? 'infx-badge-provider'
                                        : 'infx-badge-ok'
                                "
                                :title="sourceLabel(r.source)"
                                >{{ r.routing }}</span
                            >
                        </td>
                        <td class="mono">
                            <template v-if="r.provider">{{
                                r.provider
                            }}</template>
                            <template v-else>config.toml</template>
                            · {{ r.model }}
                        </td>
                        <td class="mono">{{ fmtNum(r.calls) }}</td>
                        <td class="mono">
                            {{ fmtTokens(r.promptTokens) }} /
                            {{ fmtTokens(r.completionTokens) }}
                        </td>
                        <td class="mono">{{ fmtTokens(r.totalTokens) }}</td>
                        <td class="mono infx-muted">{{
                            fmtDuration(r.avgDurationMS)
                        }}</td>
                        <td class="infx-muted infx-nowrap">{{
                            fmtWhen(r.lastUsedAt)
                        }}</td>
                    </tr>
                </tbody>
            </table>

            <details
                v-if="statsView && statsView.recent && statsView.recent.length"
                class="infx-recent"
            >
                <summary>
                    Recent calls ({{ statsView.recent.length }})
                </summary>
                <ul class="infx-recent-list">
                    <li
                        v-for="(c, i) in statsView.recent"
                        :key="i"
                        :class="{ 'infx-recent-err': !c.ok }"
                    >
                        <span class="infx-muted mono">{{ fmtWhen(c.at) }}</span>
                        <span>{{ c.label || c.usage }}</span>
                        <span
                            class="infx-badge"
                            :class="
                                routingOf(c.source) === 'remote'
                                    ? 'infx-badge-provider'
                                    : 'infx-badge-ok'
                            "
                            >{{ routingOf(c.source) }}</span
                        >
                        <span class="mono">{{ c.model }}</span>
                        <span class="mono infx-muted"
                            >{{ fmtTokens(c.total_tokens) }} tok ·
                            {{ fmtDuration(c.duration_ms) }}</span
                        >
                        <span v-if="!c.ok" class="infx-err-inline mono">{{
                            c.error
                        }}</span>
                    </li>
                </ul>
            </details>

            <ul v-if="warnings.length" class="infx-warnings">
                <li v-for="w in warnings" :key="w">{{ w }}</li>
            </ul>

            <div class="infx-toolbar">
                <button class="btn-ghost btn-sm" :disabled="busy" @click="runTest()">
                    {{ busy ? "Testing…" : "Test connection" }}
                </button>
            </div>
            <p v-if="testSummary" class="infx-info" :class="{ 'infx-err': testSummary.err }">
                {{ testSummary.text }}
            </p>
        </template>

        <!-- ==================== Editor ==================== -->
        <template v-else>
            <div class="infx-field">
                <label class="infx-label">Provider</label>
                <select v-model="draft.provider" class="infx-select">
                    <option value="openrouter">OpenRouter</option>
                    <option value="mistral">Mistral</option>
                    <option value="compatible">
                        OpenAI-compatible (custom endpoint)
                    </option>
                </select>
            </div>

            <div class="infx-field">
                <label class="infx-label">
                    Base URL
                    <span
                        v-if="providerHasDefault"
                        class="infx-muted infx-label-opt"
                        >(optional — the provider's endpoint is built in)</span
                    >
                </label>
                <template v-if="showBaseURLField">
                    <input
                        v-model="draft.base_url"
                        type="text"
                        class="infx-input mono"
                        :placeholder="providerDefaultBaseURL"
                    />
                    <p class="infx-help">
                        <template v-if="!providerHasDefault">
                            <strong>Required.</strong>
                        </template>
                        <template v-else>
                            Empty uses the provider default.
                        </template>
                        Any common shape works — an API root like
                        <span class="mono">https://openrouter.ai/api</span>,
                        an OpenAI-style base ending in
                        <span class="mono">/v1</span>, or the full endpoint;
                        the app normalizes it to
                        <span class="mono">&lt;base&gt;/v1/chat/completions</span
                        >.
                        <button
                            v-if="providerHasDefault && draft.base_url.trim()"
                            type="button"
                            class="btn-ghost btn-sm"
                            @click="clearBaseURLOverride"
                        >
                            Use provider default
                        </button>
                    </p>
                </template>
                <p v-else class="infx-help">
                    Uses the provider's built-in endpoint:
                    <span class="mono"
                        >{{ providerDefaultBaseURL }}/v1/chat/completions</span
                    >
                    <button
                        type="button"
                        class="btn-ghost btn-sm"
                        @click="endpointOverrideOpen = true"
                    >
                        Override endpoint…
                    </button>
                </p>
            </div>

            <div class="infx-field">
                <label class="infx-label">API Key (write-only)</label>
                <div class="infx-key-row">
                    <input
                        v-model="draft.api_key"
                        type="password"
                        class="infx-input mono"
                        autocomplete="off"
                        :placeholder="
                            keySet
                                ? 'Key stored — leave empty to keep, type to replace'
                                : 'Paste the provider API key'
                        "
                    />
                    <button
                        v-if="keySet"
                        class="btn-ghost btn-sm"
                        :disabled="busy"
                        @click="clearApiKey"
                    >
                        Clear stored key
                    </button>
                </div>
                <p class="infx-help">
                    The key is stored server-side and never displayed again —
                    note views return only whether one is set.
                </p>
            </div>

            <div class="infx-field">
                <label class="infx-label">Default tier</label>
                <select v-model="draft.default_tier" class="infx-select">
                    <option value="">None — only explicit usage mappings bind</option>
                    <option
                        v-for="tier in TIERS"
                        :key="tier"
                        :value="tier"
                    >
                        {{ tier }}
                    </option>
                </select>
                <p class="infx-help">
                    Usages without an explicit mapping fall back to this tier.
                </p>
            </div>

            <h4 class="infx-sub">
                Tier models
                <button
                    class="btn-ghost btn-sm infx-sub-btn"
                    :disabled="busy"
                    @click="loadModels"
                >
                    {{ modelsBtnLabel }}
                </button>
            </h4>
            <div v-for="tier in TIERS" :key="tier" class="infx-tier-row">
                <span class="infx-tier-name">{{
                    tier
                }}<span
                    v-if="draft.default_tier === tier"
                    class="infx-tag"
                    >default</span
                ></span>
                <input
                    v-model="draft.tiers[tier].model"
                    type="text"
                    class="infx-input mono infx-model-input"
                    list="infx-models"
                    placeholder="provider/model-id"
                />
                <button
                    class="btn-ghost btn-sm"
                    :disabled="!draft.tiers[tier].model || busy"
                    @click="runTest(tier)"
                >
                    Test
                </button>
                <p
                    v-if="testResults[tier]"
                    class="infx-test-result"
                    :class="{ 'infx-err': testResults[tier].err }"
                >
                    {{ testResults[tier].text }}
                </p>
            </div>
            <datalist id="infx-models">
                <option v-for="m in models" :key="m.id" :value="m.id">
                    {{ m.name }}
                </option>
            </datalist>

            <h4 class="infx-sub">Jev (decision model)</h4>
            <div class="infx-field">
                <label class="infx-label">Base URL</label>
                <input
                    v-model="draft.jev.base_url"
                    type="text"
                    class="infx-input mono"
                    :placeholder="jevDefaultBaseURL + ' (default)'"
                />
            </div>
            <div class="infx-field">
                <label class="infx-label">Model</label>
                <div class="infx-key-row">
                    <input
                        v-model="draft.jev.model"
                        type="text"
                        class="infx-input mono"
                        :placeholder="jevDefaultModel + ' (default)'"
                    />
                    <button
                        class="btn-ghost btn-sm"
                        :disabled="busy"
                        @click="runJevTest"
                    >
                        {{ busy ? "Testing…" : "Test" }}
                    </button>
                </div>
                <p
                    v-if="jevTestResult"
                    class="infx-test-result"
                    :class="{ 'infx-err': jevTestResult.err }"
                >
                    {{ jevTestResult.text }}
                </p>
            </div>
            <div class="infx-field">
                <label class="infx-label">API Key (write-only)</label>
                <div class="infx-key-row">
                    <input
                        v-model="draft.jev.api_key"
                        type="password"
                        class="infx-input mono"
                        autocomplete="off"
                        :placeholder="
                            draft.jev.api_key_set
                                ? 'unchanged — key stored'
                                : 'set API key'
                        "
                    />
                    <button
                        v-if="draft.jev.api_key_set"
                        class="btn-ghost btn-sm"
                        :disabled="busy"
                        @click="clearJevKey"
                    >
                        Clear stored key
                    </button>
                </div>
            </div>
            <p class="infx-help">
                Empty base URL/model use the built-in defaults
                (<span class="mono">{{ jevDefaultBaseURL }}</span> /
                <span class="mono">{{ jevDefaultModel }}</span
                >); the key is write-only — stored server-side and never
                displayed again.
            </p>

            <h4 class="infx-sub">
                Usage mappings
                <button
                    class="btn-ghost btn-sm infx-sub-btn"
                    title="Clear every usage mapping and the default tier so all usages use the config.toml system defaults again"
                    @click="resetUsageMappings"
                >
                    Reset to system defaults
                </button>
            </h4>
            <p class="infx-help">
                This note is the app's single LLM Inferencer — its mappings
                apply app-wide. Unmapped usages keep using the system
                defaults from config.toml (shown per usage); "Local
                (config.toml)" pins a usage to those defaults even when you
                set a default tier.
            </p>
            <div v-for="u in usageRows" :key="u.id" class="infx-usage-row">
                <div class="infx-usage-head">
                    <span class="infx-usage-label">{{ u.label }}</span>
                    <span
                        class="infx-tag"
                        :class="u.wired ? 'infx-tag-ok' : 'infx-tag-mut'"
                        :title="u.description"
                    >
                        {{ u.wired ? "active" : "pending backend wiring" }}
                    </span>
                </div>
                <div class="infx-usage-controls">
                    <select
                        :value="usageMode(u.id)"
                        class="infx-select"
                        @change="setUsageMode(u.id, $event.target.value)"
                    >
                        <option value="none">Not mapped (system default)</option>
                        <option value="tier">By tier</option>
                        <option value="model">Direct model</option>
                        <option value="local">Local (config.toml)</option>
                        <option v-if="u.decision && jevUsable" value="jev">
                            Jev (decision model)
                        </option>
                    </select>
                    <select
                        v-if="usageMode(u.id) === 'tier'"
                        :value="draft.usages[u.id]?.tier || ''"
                        class="infx-select"
                        @change="setUsageTier(u.id, $event.target.value)"
                    >
                        <option
                            v-for="tier in TIERS"
                            :key="tier"
                            :value="tier"
                        >
                            {{ tier }}
                        </option>
                    </select>
                    <input
                        v-if="usageMode(u.id) === 'model'"
                        :value="draft.usages[u.id]?.model || ''"
                        type="text"
                        class="infx-input mono"
                        list="infx-models"
                        placeholder="provider/model-id"
                        @input="setUsageModel(u.id, $event.target.value)"
                    />
                </div>
                <p class="infx-help infx-resolv">
                    Resolves to <span class="mono">{{ u.model }}</span> via
                    <span class="mono">{{ u.source }}</span>
                    <template v-if="u.sysModel">
                        · System default:
                        <span class="mono">{{ u.sysText }}</span>
                    </template>
                </p>
                <p
                    v-if="usageMode(u.id) === 'tier' && !u.model"
                    class="infx-help infx-help-warn"
                >
                    That tier has no model yet — set it in Tier models above.
                </p>
            </div>

            <p v-if="actionError" class="infx-err">{{ actionError }}</p>
        </template>
    </div>
</template>

<script setup>
import { computed, reactive, ref, watch } from "vue";
import { useNoteTypeSync } from "../shared/useNoteTypeSync.js";
import { clearStoredApiKey, clearStoredJevKey } from "./apiKey.js";
import {
    TIERS,
    normalizeUsages,
    usageModeOf,
    bindingForMode,
    emitUsages,
    systemDefaultText,
} from "./usages.js";
import {
    analyticsRows,
    fmtDuration,
    fmtNum,
    fmtTokens,
    fmtWhen,
    hasStats,
    percentOf,
    routingOf,
    sourceLabel,
} from "./stats.js";

/**
 * LLM Inferencer note-type component.
 *
 * The note type is a singleton: exactly ONE llm_inferencer note exists per
 * app and its mappings apply globally.
 *
 * Editor: provider/base URL/write-only API key, four tier models
 * (big/middle/small/tiny), a nested "Jev (decision model)" block (a second
 * provider with its own write-only key, docs/RSSReader.md §15.2), and
 * per-usage bindings — a tier of this provider, a direct model, "Local
 * (config.toml)" (an explicit pin to the system defaults), or "Jev" for
 * decision usages. A "Reset to system defaults" button clears all mappings
 * (and the default tier) so every usage uses the config.toml defaults
 * again. The draft is emitted via update:customData; an empty api_key
 * keeps the stored key (write-only semantics), an explicit value replaces
 * it.
 *
 * Viewer: resolved bindings with the system (config.toml) default shown
 * next to every usage, plus status from the server view (the parent routes
 * plugin.view into the uiSchema prop).
 */

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
    // Accepted from view-only render hosts; declared to avoid DOM fallthrough.
    disableCustomDataUpdates: { type: Boolean, default: false },
});

const emit = defineEmits([
    "selectNote",
    "update:customData",
    "syncCustomData",
]);

const PROVIDER_DEFAULTS = {
    openrouter: "https://openrouter.ai/api",
    mistral: "https://api.mistral.ai",
    compatible: "",
};

// Built-in defaults of the nested jev block (docs/RSSReader.md §15.2). The
// server view carries the same values (view.jev.default_base_url /
// default_model) and wins when present.
const JEV_DEFAULT_BASE_URL = "https://api.typesafe.ai";
const JEV_DEFAULT_MODEL = "jev-1.16.0";

// Human-readable provider names for the header badge; the server-provided
// view.provider_label wins, this is the client-side fallback.
const PROVIDER_LABELS = {
    openrouter: "OpenRouter",
    mistral: "Mistral",
    compatible: "OpenAI-compatible",
};
function providerLabel(provider) {
    return PROVIDER_LABELS[provider] || provider || "—";
}

// --- server view (routed into uiSchema by the parent) ---
const view = ref(null);
watch(
    () => props.uiSchema,
    (v) => {
        if (v && (v.usages !== undefined || v.tiers !== undefined)) {
            view.value = v;
        }
    },
    { immediate: true },
);

// --- draft (config channel) ---
function emptyTier() {
    return { model: "", base_url: "" };
}

function emptyJev() {
    return { base_url: "", model: "", api_key: "", api_key_set: false };
}

function emptyDraft() {
    return {
        provider: "openrouter",
        base_url: "",
        api_key: "",
        api_key_set: false,
        default_tier: "",
        tiers: {
            big: emptyTier(),
            middle: emptyTier(),
            small: emptyTier(),
            tiny: emptyTier(),
        },
        usages: {},
        jev: emptyJev(),
    };
}

function normalize(raw, { currentDraft = null } = {}) {
    const d = emptyDraft();
    d.provider = raw?.provider || "openrouter";
    d.base_url = raw?.base_url || "";
    // The server never returns the key. Preserve an in-progress local key for
    // external/echo comparisons; note changes pass null and reset it.
    d.api_key = currentDraft?.api_key || "";
    d.api_key_set = !!raw?.api_key_set;
    d.default_tier = raw?.default_tier || "";
    for (const tier of TIERS) {
        const t = raw?.tiers?.[tier];
        if (t && typeof t === "object") {
            d.tiers[tier] = { model: t.model || "", base_url: t.base_url || "" };
        }
    }
    d.usages = normalizeUsages(raw?.usages);
    // The nested jev block (the second provider next to the chat provider) is
    // absent when nothing is stored. Its key is write-only like the chat
    // key's — the server never returns it, so an in-progress local key is
    // preserved for external/echo comparisons and reset on note changes.
    const jev = raw?.jev;
    if (jev && typeof jev === "object") {
        d.jev = {
            base_url: jev.base_url || "",
            model: jev.model || "",
            api_key: currentDraft?.jev?.api_key || "",
            api_key_set: !!jev.api_key_set,
        };
    } else {
        d.jev.api_key = currentDraft?.jev?.api_key || "";
    }
    return d;
}

const draft = reactive(emptyDraft());

// --- derived state ---
const providerDefaultBaseURL = computed(
    () => PROVIDER_DEFAULTS[draft.provider] || "",
);

// Known providers carry a built-in endpoint — the Base URL is only necessary
// for "compatible" endpoints or as a deliberate provider-default override.
const providerHasDefault = computed(() => !!PROVIDER_DEFAULTS[draft.provider]);
const endpointOverrideOpen = ref(false);
const showBaseURLField = computed(
    () =>
        !providerHasDefault.value ||
        !!draft.base_url.trim() ||
        endpointOverrideOpen.value,
);
function clearBaseURLOverride() {
    draft.base_url = "";
    endpointOverrideOpen.value = false;
}

const effectiveBaseURL = computed(() => {
    if (view.value) return view.value.base_url || view.value.default_base_url || "";
    return draft.base_url || providerDefaultBaseURL.value;
});

// The jev block's built-in defaults — the server view's values win, the
// constants above are the fallback for older servers without view.jev.
const jevDefaultBaseURL = computed(
    () => view.value?.jev?.default_base_url || JEV_DEFAULT_BASE_URL,
);
const jevDefaultModel = computed(
    () => view.value?.jev?.default_model || JEV_DEFAULT_MODEL,
);

const keySet = computed(() => {
    if (view.value) return !!view.value.api_key_set;
    return !!draft.api_key_set;
});

const verdict = computed(() => {
    if (!view.value) return "";
    const usages = view.value.usages || [];
    const bound = usages.some((u) => u.binding);
    if (!bound) {
        return "Nothing is mapped to this provider — every usage currently uses the system (config.toml) defaults. Map a usage below or set a default tier to route usages through this provider.";
    }
    const unwired = usages.filter((u) => u.binding && !u.wired) || [];
    if (unwired.length) {
        return `Configured mappings for ${unwired.length} usage(s) take effect once the backend routes them through inferencer notes.`;
    }
    return "";
});

const tierRows = computed(() => {
    if (view.value && Array.isArray(view.value.tiers)) {
        return view.value.tiers.map((t) => ({
            tier: t.tier,
            model: t.model,
            base_url: t.base_url || "",
        }));
    }
    return TIERS.filter((t) => draft.tiers[t].model).map((t) => ({
        tier: t,
        model: draft.tiers[t].model,
        base_url: draft.tiers[t].base_url || "",
    }));
});

// The usage catalog + effective resolution per usage. With the view
// present (saved note), every row carries the system default from
// config.toml; the draft decides what each usage currently resolves to:
// an explicit binding, a local pin, the note's default tier, or — last —
// the system default.
const usageRows = computed(() => {
    const rowsFor = (id, label, description, wired, incomplete, sys, decision) => {
        const sysText = systemDefaultText(sys);
        const local = draft.usages[id];
        let bindLabel = "—";
        let model = sys?.model || "—";
        let source = "system default";
        if (local?.local) {
            bindLabel = "local: config.toml";
            model = sys?.model || "—";
            source = "local (config.toml)";
        } else if (local?.jev) {
            // Bound to the nested jev block (decision usages only): the
            // effective model is the draft's, then the stored one, then
            // the built-in default.
            bindLabel = "jev";
            model =
                draft.jev.model.trim() ||
                view.value?.jev?.model ||
                view.value?.jev?.default_model ||
                JEV_DEFAULT_MODEL;
            source = "jev (decision model)";
        } else if (local?.tier) {
            const m = (draft.tiers[local.tier]?.model || "").trim();
            bindLabel = `tier ${local.tier}`;
            if (m) {
                model = m;
                source = "this note";
            } else {
                bindLabel = `tier ${local.tier} (no model)`;
                model = sys?.model || "—";
                source = "system default";
            }
        } else if (local?.model) {
            bindLabel = `model ${local.model}`;
            model = local.model;
            source = "this note";
        } else if (draft.default_tier) {
            const m = (draft.tiers[draft.default_tier]?.model || "").trim();
            if (m) {
                bindLabel = `default tier ${draft.default_tier}`;
                model = m;
                source = "this note";
            } else {
                bindLabel = `default tier ${draft.default_tier} (no model)`;
                model = sys?.model || "—";
                source = "system default";
            }
        }
        return {
            id,
            label,
            description,
            wired,
            incomplete: !!incomplete,
            decision: !!decision,
            bindLabel,
            model,
            source,
            pinned: !!local?.local,
            sysTier: sys?.tier || "",
            sysModel: sys?.model || "",
            sysText,
        };
    };

    if (view.value && Array.isArray(view.value.usages)) {
        return view.value.usages.map((u) =>
            rowsFor(
                u.id,
                u.label,
                u.description,
                u.wired,
                u.incomplete,
                u.system_default,
                u.decision,
            ),
        );
    }
    // No server view yet (unsaved note): only the mapped usages are known.
    return Object.keys(draft.usages).map((id) =>
        rowsFor(id, id, "", false, false, null, false),
    );
});

// The "Jev" binding mode is offered only for decision usages and only when
// the nested jev block is usable: something is typed in the draft block, or
// the server reports a stored (configured) block.
const jevUsable = computed(() => {
    const j = draft.jev;
    const typed = j.base_url.trim() || j.model.trim() || j.api_key.trim();
    return !!typed || !!view.value?.jev?.configured;
});

const warnings = computed(() => view.value?.warnings || []);

// --- statistics (the call ledger the server aggregates into the view) ---
const statsView = computed(() => view.value?.stats || null);
const statsHas = computed(() => hasStats(statsView.value));
const statsRows = computed(() => analyticsRows(statsView.value?.rows));
const statsTotalCalls = computed(
    () => Number(statsView.value?.totals?.calls) || 0,
);
const statsTotalTokens = computed(
    () => Number(statsView.value?.totals?.total_tokens) || 0,
);
const statsRetentionDays = computed(
    () => statsView.value?.retention_days || 90,
);
// Local↔remote share of the token budget ("" when nothing ran yet).
const remoteTokenShare = computed(() =>
    percentOf(statsView.value?.remote?.total_tokens, statsTotalTokens.value),
);
const localTokenShare = computed(() =>
    percentOf(statsView.value?.local?.total_tokens, statsTotalTokens.value),
);

// Clear the app's LLM call ledger via the clear_stats action, then patch
// the local view copy to zeroed aggregates (the server view refreshes on
// the next note load).
function zeroSplit() {
    return {
        calls: 0,
        errors: 0,
        prompt_tokens: 0,
        completion_tokens: 0,
        total_tokens: 0,
    };
}

async function clearStats() {
    if (
        !window.confirm(
            "Delete ALL recorded LLM call statistics?\n" +
                "Every app feature's tokens, routing, and latency history — " +
                "local and remote — will be gone. This cannot be undone.",
        )
    ) {
        return;
    }
    const res = await runAction("clear_stats", {});
    if (!res) return;
    if (view.value) {
        view.value = {
            ...view.value,
            stats: {
                rows: [],
                recent: [],
                totals: zeroSplit(),
                local: zeroSplit(),
                remote: zeroSplit(),
                first_recorded_at: "",
                last_recorded_at: "",
                retention_days: statsRetentionDays.value,
            },
        };
    }
}

function snapshotDraft(val) {
    // Use the same canonical shape as external hydration while retaining the
    // local write-only key so typing or clearing it still counts as an edit.
    return normalize(val, { currentDraft: val });
}

function serializeDraft(val) {
    // Emit only meaningful fields: the backend rejects tier entries without a
    // model, the local draft always renders all four tiers, and the write-only
    // API key is sent only when the user actually typed one (empty = keep).
    // Usage bindings are whitelisted to the rows the editor renders — junk
    // keys can never reach the server from here.
    const payload = {
        provider: val.provider,
        base_url: val.base_url.trim(),
        default_tier: val.default_tier,
        api_key_set: val.api_key_set,
        usages: emitUsages(val.usages, usageRows.value.map((r) => r.id)),
        tiers: {},
    };
    if (val.api_key.trim()) {
        payload.api_key = val.api_key.trim();
    }
    for (const tier of TIERS) {
        const t = val.tiers[tier];
        if (t && t.model && t.model.trim()) {
            payload.tiers[tier] = {
                model: t.model.trim(),
                base_url: (t.base_url || "").trim(),
            };
        }
    }
    // The nested jev block rides along only when it carries something: a
    // payload WITHOUT a jev object preserves the stored block server-side
    // (clients that don't know jev must not wipe it), so an all-empty block
    // emits nothing. The key stays write-only — sent only when typed — and
    // api_key_set is never emitted (read-only, computed by the server).
    const jev = val.jev || {};
    const jevBaseURL = (jev.base_url || "").trim();
    const jevModel = (jev.model || "").trim();
    const jevAPIKey = (jev.api_key || "").trim();
    if (jevBaseURL || jevModel || jevAPIKey) {
        payload.jev = { base_url: jevBaseURL, model: jevModel };
        if (jevAPIKey) {
            payload.jev.api_key = jevAPIKey;
        }
    }
    return payload;
}

const noteTypeSync = useNoteTypeSync(props, emit, {
    draft,
    normalize,
    serialize: serializeDraft,
    snapshot: snapshotDraft,
    syncEventName: "syncCustomData",
});

// --- usage mapping helpers ---
function usageMode(id) {
    return usageModeOf(draft.usages[id]);
}

function setUsageMode(id, mode) {
    const binding = bindingForMode(mode, draft.usages[id]);
    if (!binding) {
        delete draft.usages[id];
    } else {
        draft.usages[id] = binding;
    }
}

function setUsageTier(id, tier) {
    draft.usages[id] = { tier };
}

function setUsageModel(id, model) {
    draft.usages[id] = { model: model.trim() };
    if (!draft.usages[id].model) delete draft.usages[id];
}

// Reset every override so all usages resolve through the config.toml
// system defaults again: clears the usage map and the default tier.
// Provider, endpoint, API key, and the tier model definitions stay.
function resetUsageMappings() {
    const mapped = Object.keys(draft.usages).length;
    const parts = ["Reset all usage mappings and the default tier?"];
    if (mapped) parts.push(`${mapped} mapped usage(s) will be cleared.`);
    parts.push(
        "Every usage then uses the system (config.toml) defaults again.",
    );
    if (!window.confirm(parts.join(" "))) return;
    draft.default_tier = "";
    Object.keys(draft.usages).forEach((id) => delete draft.usages[id]);
}

// --- actions ---
const busy = ref(false);
const actionError = ref("");
const models = ref([]);
const modelsLoaded = ref(0);
const modelsBtnLabel = computed(() =>
    modelsLoaded.value
        ? `Reload models (${modelsLoaded.value})`
        : "Load models from provider",
);

const testSummary = ref(null);
const testResults = reactive({});
const jevTestResult = ref(null);

async function runAction(actionID, params) {
    busy.value = true;
    actionError.value = "";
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

function testText(res) {
    if (!res) return { err: true, text: actionError.value || "Action failed" };
    if (res.ok) {
        return {
            err: false,
            text: `✓ ${res.latency_ms} ms — "${String(res.reply || "").slice(0, 40)}"`,
        };
    }
    return { err: true, text: `✕ ${res.error || "provider error"}` };
}

async function runTest(tier) {
    if (tier) {
        const res = await runAction("test", { tier });
        testResults[tier] = testText(res);
        return;
    }
    const res = await runAction("test", {});
    testSummary.value = testText(res);
}

// The jev arm of the test action answers with the versioned model that
// answered plus the noul probability — no generated reply text.
function jevTestText(res) {
    if (!res) return { err: true, text: actionError.value || "Action failed" };
    if (res.ok) {
        const prob =
            typeof res.probability === "number"
                ? ` · p ${Number(res.probability.toFixed(3))}`
                : "";
        return {
            err: false,
            text: `✓ ${res.latency_ms} ms — ${res.model || "jev"}${prob}`,
        };
    }
    return { err: true, text: `✕ ${res.error || "provider error"}` };
}

async function runJevTest() {
    const res = await runAction("test", { jev: true });
    jevTestResult.value = jevTestText(res);
}

async function loadModels() {
    const res = await runAction("list_models", {});
    if (!res) return;
    models.value = res.models || [];
    modelsLoaded.value = res.total || models.value.length;
}

async function clearApiKey() {
    const cleared = await clearStoredApiKey({
        runAction,
        draft,
        view,
        sync: noteTypeSync,
    });
    if (cleared) actionError.value = "";
}

async function clearJevKey() {
    const cleared = await clearStoredJevKey({
        runAction,
        draft,
        view,
        sync: noteTypeSync,
    });
    if (cleared) actionError.value = "";
}
</script>

<style scoped>
.infx {
    display: flex;
    flex-direction: column;
    gap: 0.6rem;
}
.infx-header {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
}
.infx-badge {
    font-size: 0.72rem;
    padding: 2px 10px;
    border-radius: 2px;
    background: rgba(127, 127, 127, 0.14);
    white-space: nowrap;
}
.infx-badge-provider {
    background: rgba(64, 120, 192, 0.25);
}
.infx-badge-ok {
    background: rgba(60, 150, 90, 0.22);
    color: #4fc27d;
}
.infx-badge-warn {
    background: rgba(190, 130, 40, 0.2);
    color: #d8a04a;
}
.infx-badge-solo {
    background: rgba(140, 90, 180, 0.22);
    color: #b98cd6;
}
.infx-base-url {
    font-size: 0.75rem;
    opacity: 0.7;
    word-break: break-all;
}
.infx-field {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
}
.infx-label {
    font-size: 0.78rem;
    opacity: 0.85;
}
.infx-label-opt {
    font-weight: normal;
    opacity: 0.65;
}
.infx-help {
    font-size: 0.75rem;
    opacity: 0.65;
    margin: 0;
}
.infx-help-warn {
    color: #d8a04a;
    opacity: 1;
}
.infx-input,
.infx-select {
    background: var(--bg-2, #1d1f24);
    border: 1px solid rgba(127, 127, 127, 0.3);
    border-radius: 3px;
    color: inherit;
    padding: 6px 10px;
    font-size: 0.85rem;
    min-width: 0;
}
.infx-key-row {
    display: flex;
    gap: 0.5rem;
    align-items: center;
}
.infx-key-row .infx-input {
    flex: 1;
}
.infx-sub {
    font-size: 0.85rem;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    opacity: 0.8;
    margin: 0.9rem 0 0.2rem;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
}
.infx-tier-row {
    display: grid;
    grid-template-columns: 84px 1fr auto;
    gap: 0.5rem;
    align-items: center;
    padding: 0.2rem 0;
    position: relative;
}
.infx-model-input {
    width: 100%;
}
.infx-test-result {
    grid-column: 1 / -1;
    font-size: 0.75rem;
    margin: 0;
    opacity: 0.85;
}
.infx-tier-name {
    font-size: 0.82rem;
    text-transform: capitalize;
    display: flex;
    align-items: center;
    gap: 0.35rem;
}
.infx-tag {
    font-size: 0.65rem;
    padding: 1px 7px;
    border-radius: 2px;
    background: rgba(127, 127, 127, 0.16);
    text-transform: none;
}
.infx-tag-ok {
    background: rgba(60, 150, 90, 0.22);
    color: #4fc27d;
}
.infx-tag-mut {
    background: rgba(127, 127, 127, 0.16);
    opacity: 0.75;
}
.infx-table {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.82rem;
}
.infx-table th {
    text-align: left;
    font-size: 0.72rem;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    opacity: 0.65;
    padding: 0.25rem 0.5rem 0.25rem 0;
    border-bottom: 1px solid rgba(127, 127, 127, 0.2);
}
.infx-table td {
    padding: 0.3rem 0.5rem 0.3rem 0;
    border-bottom: 1px solid rgba(127, 127, 127, 0.1);
    vertical-align: top;
}
.infx-incomplete {
    color: #d8a04a;
}
.infx-usage-row {
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
    padding: 0.45rem 0;
    border-bottom: 1px solid rgba(127, 127, 127, 0.1);
}
/* --- statistics block --- */
.infx-stats-strip {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.9rem;
    padding: 0.45rem 0;
    font-size: 0.8rem;
}
.infx-stat {
    display: flex;
    flex-direction: column;
    gap: 0.1rem;
}
.infx-stat-n {
    font-size: 1.05rem;
}
.infx-stat-l {
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    opacity: 0.65;
}
.infx-split {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
    margin-left: auto;
}
.infx-tag-err {
    background: rgba(200, 80, 70, 0.25);
    color: #e06c60;
}
.infx-err-inline {
    color: #e06c60;
}
.infx-nowrap {
    white-space: nowrap;
}
.infx-danger {
    color: #e06c60;
}
.infx-recent {
    font-size: 0.78rem;
    opacity: 0.9;
}
.infx-recent summary {
    cursor: pointer;
    opacity: 0.75;
    margin: 0.35rem 0;
}
.infx-recent-list {
    list-style: none;
    margin: 0.25rem 0 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
}
.infx-recent-list li {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.5rem;
}
.infx-recent-err {
    color: #e06c60;
}
.infx-usage-head {
    display: flex;
    align-items: center;
    gap: 0.5rem;
}
.infx-usage-label {
    font-size: 0.85rem;
}
.infx-usage-controls {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    align-items: center;
}
.infx-usage-controls .infx-input {
    flex: 1;
    min-width: 200px;
}
.infx-resolved {
    font-size: 0.75rem;
    opacity: 0.7;
}
.infx-resolv .mono {
    opacity: 0.9;
}
.infx-warnings {
    font-size: 0.78rem;
    color: #d8a04a;
    margin: 0.5rem 0 0;
    padding-left: 1rem;
}
.infx-toolbar {
    display: flex;
    gap: 0.5rem;
    margin-top: 0.4rem;
}
.infx-info {
    font-size: 0.8rem;
    margin: 0.25rem 0 0;
}
.infx-err {
    color: #e06c60;
    font-size: 0.8rem;
    margin: 0.25rem 0 0;
    white-space: pre-wrap;
    word-break: break-word;
}
.mono {
    font-family: var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace);
}
.infx-muted {
    opacity: 0.6;
}
</style>
