<template>
    <div class="mastodon-panel">
        <!-- Settings: edit mode, or a not-yet-configured note -->
        <div v-if="showSettings" class="masto-settings">
            <h3 class="masto-heading">MASTODON</h3>
            <p class="masto-hint">
                Enter your instance URL and log in with Mastodon — the
                authorize page opens in a new tab; once you approve, this tab
                connects automatically. The token is stored on the server and
                never shown.
            </p>
            <label class="masto-field">
                <span class="masto-label">INSTANCE URL</span>
                <input
                    v-model="draft.instance"
                    type="text"
                    class="masto-input"
                    placeholder="https://mastodon.social"
                    @input="emitDraft"
                />
            </label>
            <label class="masto-field">
                <span class="masto-label">APP NAME (SEEN ON POSTS)</span>
                <input
                    v-model="draft.client_name"
                    type="text"
                    class="masto-input"
                    maxlength="60"
                    placeholder="MentisEterna"
                    @input="emitDraft"
                />
            </label>
            <label class="masto-field">
                <span class="masto-label">APP WEBSITE</span>
                <input
                    v-model="draft.client_website"
                    type="url"
                    class="masto-input"
                    placeholder="https://my-site.example"
                    @input="emitDraft"
                />
            </label>
            <p v-if="identityHint" class="masto-hint">
                {{ identityHint }}
            </p>
            <label class="masto-field">
                <span class="masto-label">NOTIFICATION POLL (MIN)</span>
                <select
                    v-model.number="draft.poll_minutes"
                    class="masto-input"
                    @change="emitDraft"
                >
                    <option :value="5">5</option>
                    <option :value="15">15</option>
                    <option :value="30">30</option>
                    <option :value="60">60</option>
                    <option :value="180">180</option>
                </select>
            </label>
            <div class="masto-row">
                <button
                    class="btn-primary"
                    :disabled="oauthWaiting || !draft.instance"
                    @click="doOAuthLogin"
                >
                    {{ oauthWaiting ? "Waiting for login…" : "Connect with Mastodon" }}
                </button>
                <button
                    class="btn-ghost"
                    :disabled="testing"
                    @click="doTestConnection"
                >
                    {{ testing ? "Testing…" : "Test Connection" }}
                </button>
                <button
                    v-if="draft.access_token_set"
                    class="btn-danger"
                    :disabled="clearing"
                    @click="doClearToken"
                >
                    Disconnect
                </button>
                <button
                    v-if="!editing"
                    class="btn-ghost"
                    @click="showSettings = false"
                >
                    Back
                </button>
            </div>
            <p v-if="oauthWaiting" class="masto-ok">
                Waiting for the login to complete in the other tab…
            </p>
            <p v-if="oauthBounceTarget" class="masto-err">
                Mastodon will bounce the login back to
                <strong>{{ oauthBounceTarget }}</strong>, not this tab's origin
                ({{ tabOrigin }}). That is expected behind port-forwards — but
                if the app is not reachable at that exact URL (for example a
                missing port in [server] public_base_url), the login will land
                on a 404 and never complete.
            </p>
            <p v-if="testResult" class="masto-ok">
                {{
                    testResult.ok
                        ? `✓ Connected as ${testResult.acct}`
                        : `✕ ${testResult.error}`
                }}
            </p>
            <p v-if="actionError" class="masto-err">{{ actionError }}</p>
        </div>

        <!-- Client: composer + notifications -->
        <template v-else>
            <div class="masto-composer">
                <textarea
                    v-model="postDraft"
                    class="masto-textarea"
                    rows="4"
                    maxlength="5000"
                    placeholder="What's on your mind?"
                    @keydown.ctrl.enter.prevent="doPost"
                    @keydown.meta.enter.prevent="doPost"
                ></textarea>
                <div class="masto-composer-row">
                    <select v-model="visibility" class="masto-input">
                        <option value="public">🌐 Public</option>
                        <option value="unlisted">🔓 Unlisted</option>
                        <option value="private">🔒 Followers only</option>
                        <option value="direct">✉️ Direct</option>
                    </select>
                    <span
                        class="masto-charcount"
                        :class="{ over: postDraft.length > charLimit }"
                    >
                        {{ postDraft.length }}/{{ charLimit }}
                    </span>
                    <button
                        class="btn-amber"
                        :disabled="posting || !postDraft.trim()"
                        @click="doPost"
                    >
                        {{ posting ? "Posting…" : "Post" }}
                    </button>
                </div>
            </div>

            <p v-if="postError" class="masto-err">{{ postError }}</p>
            <p v-if="lastPost" class="masto-ok">
                ✓ Posted
                <a
                    v-if="lastPostHref"
                    :href="lastPostHref"
                    target="_blank"
                    rel="noopener noreferrer"
                    >view on the instance</a
                >
            </p>

            <div class="masto-notifs">
                <div class="masto-notifs-header">
                    <span class="masto-label">
                        NOTIFICATIONS
                        <span v-if="notifications.length" class="masto-count">
                            ({{ notifications.length }})
                        </span>
                    </span>
                    <span class="masto-notifs-meta">
                        <span
                            v-if="account"
                            class="masto-account"
                            :title="account.url"
                        >
                            @{{ account.acct }}
                        </span>
                        <button
                            class="btn-ghost btn-sm"
                            :disabled="refreshing"
                            @click="doRefresh"
                        >
                            {{ refreshing ? "Refreshing…" : "↻ Refresh" }}
                        </button>
                        <button
                            v-if="editing"
                            class="btn-ghost btn-sm"
                            @click="showSettings = true"
                        >
                            ⚙ Settings
                        </button>
                    </span>
                </div>
                <p v-if="refreshError" class="masto-err">{{ refreshError }}</p>
                <div v-if="notifications.length" class="masto-notif-list">
                    <a
                        v-for="n in notifications"
                        :key="n.id"
                        :href="notifHref(n)"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="masto-notif"
                        :title="n.created_at"
                    >
                        <span class="masto-notif-type" :data-type="n.type">
                            {{ typeGlyph(n.type) }} {{ typeLabel(n.type) }}
                        </span>
                        <span class="masto-notif-body">
                            <span class="masto-notif-author">
                                {{ n.display_name || n.acct }}
                                <span class="masto-notif-acct">@{{ n.acct }}</span>
                            </span>
                            <span v-if="n.status_text" class="masto-notif-text">
                                {{ n.status_text }}
                            </span>
                            <span class="masto-notif-time">
                                {{ fmtAgo(n.created_at) }}
                            </span>
                        </span>
                    </a>
                </div>
                <p v-else class="masto-empty">
                    No notifications yet — hit Refresh to fetch the latest.
                </p>
            </div>
        </template>
    </div>
</template>

<script setup>
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";
import { fetchNote } from "../../api.js";
import { usePluginAction } from "../shared/usePluginAction.js";
import { liveSeq, onJobChanged, subscribeEvents } from "../../liveEvents.js";
import { redirectBaseMismatch } from "./oauth.js";
import { notifHref, safeHref } from "./url.js";

/**
 * Mastodon note-type component: a minimal client — post statuses and read
 * notifications, nothing more.
 *
 * Settings (edit mode or an unconfigured note): instance URL + the
 * notification poll interval. Login is OAuth-ONLY: the Connect button opens
 * the instance's authorize page in a new tab and this tab polls until the
 * callback stores the token (never shown, never in the config payload).
 * The draft is emitted via update:customData; the server's SaveConfig
 * normalizes and persists it.
 *
 * View mode: composer (Ctrl+Enter posts) and the stored notifications from
 * the server view, kept fresh by the refresh action and the plugin's cron
 * job. Notification content arrives pre-flattened to plain text — it is
 * never rendered as HTML here — and every instance-supplied URL (status,
 * account, post links) passes through safeHref (url.js): only absolute
 * http(s) URLs ever become hrefs.
 */

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
});

const emit = defineEmits(["selectNote", "update:customData"]);

const {
    loading: testing,
    error: testActionError,
    execute: executeAction,
} = usePluginAction(() => props.token);

// --- char limit shown next to the composer ---
// The effective limit is instance-configured (500 is the Mastodon default);
// 500 is the reference the counter shows, the server hard-caps at 5000.
const charLimit = 500;

// --- draft config (hydrated on note identity, guard pattern) ---
const draft = reactive({
    instance: "",
    access_token_set: false,
    poll_minutes: 15,
    client_name: "",
    client_website: "",
});

let hydrating = false;

function hydrate() {
    hydrating = true;
    const cd = props.customData || {};
    draft.instance = cd.instance || "";
    draft.access_token_set = !!cd.access_token_set;
    draft.poll_minutes = Number(cd.poll_minutes) || 15;
    draft.client_name = typeof cd.client_name === "string" ? cd.client_name : "";
    draft.client_website =
        typeof cd.client_website === "string" ? cd.client_website : "";
    hydrating = false;
}

// Hydrate ONLY on note identity — never on every customData prop update:
// each edit emits update:customData, the parent feeds it back as the prop,
// and re-hydrating then would clobber the field being typed. See the guard
// pattern in RecipeNoteType.vue.
watch(() => props.note?.id, hydrate, { immediate: true });

function emitDraft() {
    if (hydrating) return;
    emit("update:customData", {
        instance: draft.instance,
        access_token_set: draft.access_token_set,
        poll_minutes: draft.poll_minutes,
        client_name: draft.client_name,
        client_website: draft.client_website,
    });
}

// The app identity (name + website shown under posts as "via <name>") is
// fixed per app registration: while a token exists, changing the fields
// alone does nothing until the next OAuth login re-registers the app.
const identityHint = computed(() => {
    if (!draft.access_token_set) return "";
    if (!draft.client_name && !draft.client_website) return "";
    return "The app name and website are registered at login — log in again (Disconnect → Connect with Mastodon) to apply a change.";
});

// --- server view data (notifications, account, config state) ---
// Hydrated from the merged customData prop (view keys) into a local ref so
// post-action refreshes can swap it without touching the draft config.
const view = ref(null);
watch(
    () => props.customData,
    (cd) => {
        if (cd && typeof cd === "object" && cd.notifications !== undefined) {
            view.value = cd;
        }
    },
    { immediate: true },
);

const configured = computed(() => !!view.value?.configured);
const account = computed(() => view.value?.account || null);
const notifications = computed(() =>
    Array.isArray(view.value?.notifications) ? view.value.notifications : [],
);

// refreshView re-fetches the note detail and swaps in the fresh server view
// (same pattern as the RSS reader: the merged prop only re-renders on the
// next note selection).
async function refreshView() {
    try {
        const fresh = await fetchNote(props.token, props.note.id);
        const v = fresh?.plugin?.view;
        if (v && typeof v === "object") {
            view.value = { ...view.value, ...v };
        }
        if (fresh?.plugin?.config) {
            hydrating = true;
            const cfg = fresh.plugin.config;
            draft.instance = cfg.instance || "";
            draft.access_token_set = !!cfg.access_token_set;
            draft.poll_minutes = Number(cfg.poll_minutes) || 15;
            hydrating = false;
        }
    } catch {
        /* transient fetch problems surface on the next interaction */
    }
}

const showSettings = ref(false);
watch(
    // configured flips when the OAuth login's poll lands the token — in
    // view mode the settings panel then yields to the client view.
    () => [props.note?.id, props.editing, configured.value],
    () => {
        showSettings.value = props.editing || !configured.value;
    },
    { immediate: true },
);

// --- composer ---
const postDraft = ref("");
const visibility = ref("public");
const posting = ref(false);
const postError = ref("");
const lastPost = ref(null);
// The "view on the instance" link: the URL is instance-supplied, so it
// renders only when safeHref accepts it (absolute http(s) only) — a
// javascript:/data: URL never becomes a clickable href.
const lastPostHref = computed(() => safeHref(lastPost.value?.url));

async function doPost() {
    if (posting.value || !postDraft.value.trim()) return;
    posting.value = true;
    postError.value = "";
    lastPost.value = null;
    try {
        const res = await executeAction(props.note.id, "post_status", {
            status: postDraft.value,
            visibility: visibility.value,
        });
        lastPost.value = res;
        postDraft.value = "";
    } catch (e) {
        postError.value = e?.message || String(e);
    } finally {
        posting.value = false;
    }
}

// --- settings actions ---
const testResult = ref(null);
const clearing = ref(false);
const oauthWaiting = ref(false);
const actionError = computed(() => testActionError.value?.message || "");

// The bounce-URL warning: when the redirect base the server actually
// registered differs from this tab's origin (public_base_url wins over the
// tab origin), the callback can land on an origin that cannot serve it —
// the classic case is a public_base_url missing the port the app is really
// served on. Set after start_oauth returns; null = no mismatch.
const tabOrigin = window.location.origin;
const oauthBounceTarget = ref(null);

// The login wait: after the authorize tab is opened, the callback route
// finishes the login server-side, shows a completion page in that tab, and
// broadcasts notes.changed (reason oauth_completed) — THIS tab refreshes
// itself from that event, no polling. A watchdog timer bounds the wait in
// case the callback never happens (tab closed, instance never bounced).
let offOAuthWatch = null;
let oauthWatchdogTimer = 0;

function stopOAuthWatch() {
    if (oauthWatchdogTimer) {
        window.clearTimeout(oauthWatchdogTimer);
        oauthWatchdogTimer = 0;
    }
    if (offOAuthWatch) {
        offOAuthWatch();
        offOAuthWatch = null;
    }
    oauthWaiting.value = false;
}

// doOAuthLogin starts the OAuth authorization-code flow: the backend
// registers the app on the instance and returns the authorize URL, which
// opens in a NEW TAB (window.location.origin — the exact origin this page
// was opened on — is passed as redirect_base, so the instance always bounces
// the browser back to the URL the user actually uses, never a hardcoded
// host). The callback tab finishes the login server-side and shows a
// completion page; THIS tab learns the token through the notes.changed
// broadcast and re-renders.
async function doOAuthLogin() {
    if (oauthWaiting.value) return;
    if (!draft.instance) return;
    oauthBounceTarget.value = null;
    const noteID = Number(props.note.id);
    const preSeq = liveSeq();
    let res;
    try {
        res = await executeAction(props.note.id, "start_oauth", {
            instance: draft.instance,
            redirect_base: window.location.origin,
            client_name: draft.client_name,
            client_website: draft.client_website,
        });
    } catch {
        // surfaced through the shared action error
        return;
    }
    if (!res?.authorize_url) return;
    oauthBounceTarget.value = redirectBaseMismatch(
        window.location.origin,
        res.redirect_base,
    );
    oauthWaiting.value = true;
    window.open(res.authorize_url, "_blank", "noopener");
    let off = null;
    const teardown = () => {
        if (off) {
            off();
            off = null;
        }
        offOAuthWatch = null;
        if (oauthWatchdogTimer) {
            window.clearTimeout(oauthWatchdogTimer);
            oauthWatchdogTimer = 0;
        }
        oauthWaiting.value = false;
    };
    // sinceSeq covers the (unlikely) case of the callback completing before
    // the start_oauth POST even resolved — the replayed event may arrive
    // synchronously inside subscribeEvents, before `off` exists; live events
    // cover the normal flow.
    off = subscribeEvents(
        ["notes.changed"],
        (msg) => {
            const ids = Array.isArray(msg.note_ids) ? msg.note_ids : [];
            if (!ids.some((id) => Number(id) === noteID)) return;
            teardown();
            refreshView();
        },
        { sinceSeq: preSeq },
    );
    offOAuthWatch = teardown;
    oauthWatchdogTimer = window.setTimeout(teardown, 5 * 60 * 1000);
}

// The notifications timeline stays fresh without any interaction: when the
// mastodon cron job (refresh_notifications) or any user-triggered refresh
// completes, the new view is fetched and rendered.
const offNotificationsJob = onJobChanged((msg) => {
    const job = msg.job;
    if (
        !job ||
        job.plugin_id !== "mastodon" ||
        job.job_name !== "refresh_notifications"
    ) {
        return;
    }
    if (job.status === "done") {
        refreshView();
    }
});

onBeforeUnmount(() => {
    stopOAuthWatch();
    offNotificationsJob();
});

async function doTestConnection() {
    testResult.value = null;
    try {
        testResult.value = await executeAction(
            props.note.id,
            "test_connection",
            {},
        );
        await refreshView();
    } catch (e) {
        testResult.value = { ok: false, error: e?.message || String(e) };
    }
}

async function doClearToken() {
    clearing.value = true;
    try {
        await executeAction(props.note.id, "clear_token", {});
        draft.access_token_set = false;
        emitDraft();
    } catch {
        // surfaced through the shared action error
    } finally {
        clearing.value = false;
    }
}

// --- notifications refresh ---
const refreshing = ref(false);
const refreshError = ref("");

async function doRefresh() {
    refreshing.value = true;
    refreshError.value = "";
    try {
        await executeAction(props.note.id, "refresh_notifications", {});
        await refreshView();
    } catch (e) {
        refreshError.value = e?.message || String(e);
    } finally {
        refreshing.value = false;
    }
}

// --- display helpers ---
const TYPE_GLYPHS = {
    mention: "💬",
    favourite: "⭐",
    reblog: "🔁",
    follow: "👤",
    follow_request: "🔒",
    poll: "📊",
    update: "✏️",
    status: "✍️",
    "admin.sign_up": "👥",
};

function typeGlyph(type) {
    return TYPE_GLYPHS[type] || "🔔";
}

function typeLabel(type) {
    return String(type || "notification").replace(/[._]/g, " ");
}

// fmtAgo renders a compact relative age for an ISO timestamp.
function fmtAgo(iso) {
    const t = Date.parse(iso);
    if (!Number.isFinite(t)) return iso || "";
    const secs = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (secs < 60) return "just now";
    if (secs < 3600) return `${Math.floor(secs / 60)}m ago`;
    if (secs < 86400) return `${Math.floor(secs / 3600)}h ago`;
    return `${Math.floor(secs / 86400)}d ago`;
}
</script>

<style scoped>
.mastodon-panel {
    margin-top: 0.75rem;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
}

.masto-heading {
    margin: 0 0 0.25rem;
    font-size: 0.85rem;
    letter-spacing: 0.12em;
    color: var(--font-color-secondary);
}

.masto-hint {
    margin: 0 0 0.75rem;
    font-size: 0.8rem;
    color: var(--font-color-secondary);
}

.masto-settings {
    display: flex;
    flex-direction: column;
    gap: 0.6rem;
    padding: 0.75rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
    background: var(--raised-bg);
}

.masto-field {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
}

.masto-label {
    font-size: 0.7rem;
    letter-spacing: 0.1em;
    color: var(--font-color-secondary);
}

.masto-input {
    padding: 0.4rem 0.5rem;
    font-family: var(--font-mono);
    font-size: 0.85rem;
    color: var(--font-color);
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
}

.masto-input:focus {
    outline: none;
    border-color: var(--accent-teal);
}

.masto-row {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
}

/* --- composer --- */
.masto-composer {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    padding: 0.75rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
    background: var(--raised-bg);
}

.masto-textarea {
    resize: vertical;
    min-height: 4.5rem;
    padding: 0.5rem;
    font-family: var(--font-mono);
    font-size: 0.9rem;
    line-height: 1.45;
    color: var(--font-color);
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
}

.masto-textarea:focus {
    outline: none;
    border-color: var(--accent-teal);
}

.masto-composer-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
}

.masto-composer-row .masto-input {
    width: auto;
}

.masto-charcount {
    margin-left: auto;
    font-size: 0.75rem;
    color: var(--font-color-secondary);
}

.masto-charcount.over {
    color: #d9534f;
}

/* --- messages --- */
.masto-ok,
.masto-err,
.masto-empty {
    margin: 0;
    font-size: 0.8rem;
}

.masto-ok {
    color: var(--accent-teal);
}

.masto-ok a {
    color: var(--accent-teal);
}

.masto-err {
    color: #d9534f;
}

.masto-empty {
    color: var(--font-color-secondary);
}

/* --- notifications --- */
.masto-notifs {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
}

.masto-notifs-header {
    display: flex;
    align-items: center;
    gap: 0.5rem;
}

.masto-notifs-meta {
    margin-left: auto;
    display: flex;
    align-items: center;
    gap: 0.5rem;
}

.masto-account {
    font-size: 0.75rem;
    color: var(--accent-teal);
}

.masto-count {
    color: var(--font-color-secondary);
}

.masto-notif-list {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
}

.masto-notif {
    display: flex;
    gap: 0.6rem;
    padding: 0.5rem 0.6rem;
    text-decoration: none;
    color: var(--font-color);
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
}

.masto-notif:hover {
    border-color: var(--accent-teal);
}

.masto-notif-type {
    flex-shrink: 0;
    align-self: flex-start;
    padding: 0.1rem 0.35rem;
    font-size: 0.7rem;
    text-transform: uppercase;
    letter-spacing: 0.08em;
    color: var(--font-color-secondary);
    border: 1px solid var(--border-color);
    border-radius: 2px;
    background: var(--panel-bg);
}

.masto-notif-type[data-type="mention"],
.masto-notif-type[data-type="favourite"],
.masto-notif-type[data-type="reblog"] {
    color: var(--accent-teal);
    border-color: var(--accent-teal);
}

.masto-notif-body {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    min-width: 0;
}

.masto-notif-author {
    font-size: 0.8rem;
    font-weight: bold;
}

.masto-notif-acct {
    font-weight: normal;
    color: var(--font-color-secondary);
}

.masto-notif-text {
    font-size: 0.8rem;
    color: var(--font-color);
    overflow-wrap: anywhere;
}

.masto-notif-time {
    font-size: 0.7rem;
    color: var(--font-color-secondary);
}

@media (max-width: 767px) {
    .masto-composer-row {
        flex-wrap: wrap;
    }

    .masto-charcount {
        margin-left: 0;
    }
}
</style>
