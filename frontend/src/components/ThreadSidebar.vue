<template>
    <aside
        ref="sidebarEl"
        class="thread-sidebar"
        :class="{ 'thread-edit-open': threadEditNoteId !== null }"
    >
        <div class="thread-sidebar-header">
            <button
                class="btn-ghost icon-btn shortcut-anchor"
                :title="getShortcutLabel('close-thread')"
                @click="close"
            >
                ✕
                <ShortcutHint
                    v-if="
                        hintsVisible && isShortcutEnabled('close-thread')
                    "
                    :label="getHintLabel('close-thread')"
                />
            </button>
            <span class="thread-sidebar-title">Thread</span>
            <button
                class="btn-ghost icon-btn shortcut-anchor"
                :title="getShortcutLabel('open-thread-main-view')"
                @click="openInMain(note)"
            >
                ⤢
                <ShortcutHint
                    v-if="
                        hintsVisible &&
                        isShortcutEnabled('open-thread-main-view')
                    "
                    :label="getHintLabel('open-thread-main-view')"
                />
            </button>
        </div>
        <div
            v-if="threadSaveError && threadEditNoteId === null"
            class="thread-save-error"
            role="alert"
        >
            {{ threadSaveError }}
        </div>
        <!-- Breadcrumb -->
        <div v-if="ancestors.length" class="thread-breadcrumb">
            <span
                v-for="(anc, i) in ancestors"
                :key="anc.id"
                class="breadcrumb-seg"
                :class="{
                    'breadcrumb-current': i === ancestors.length - 1,
                }"
                @click="openBreadcrumb(anc)"
                >{{ anc.title || "Untitled"
                }}<span
                    v-if="i < ancestors.length - 1"
                    class="breadcrumb-colon"
                    >:</span
                ></span
            >
        </div>
        <!-- Chat feed (same structure as main) -->
        <div :ref="chatFeedRef" class="chat-feed" @scroll="onFeedScroll">
            <!-- Root message: the thread note -->
            <div
                class="chat-message chat-message-root"
                :data-thread-note-id="note.id"
            >
                <div class="message-meta">
                    <span class="message-author">{{
                        note.title || "Untitled"
                    }}</span>
                    <span class="message-date">{{
                        fmtDateFull(note.created_at)
                    }}</span>
                    <span class="message-badge">root</span>
                    <button
                        v-if="threadEditNoteId !== note.id"
                        class="btn-ghost btn-sm thread-edit-button"
                        :disabled="threadSaving"
                        @click="beginThreadEdit(note)"
                    >
                        Edit
                    </button>
                </div>
                <ThreadInlineEditor
                    v-if="threadEditNoteId === note.id"
                    v-model:title="editTitle"
                    v-model:body="editBody"
                    :saving="threadSaving"
                    :error="threadSaveError"
                    :editing-elsewhere="threadEditingElsewhere"
                    @save="saveThreadEdit"
                    @cancel="cancelThreadEdit()"
                />
                <div
                    v-else
                    class="message-body markdown-body"
                    v-html="renderMarkdown(note.body, note.attachments)"
                />
                <NoteTypeRenderer
                    :key="rendererKey"
                    :note="note"
                    :token="token"
                    :editing="false"
                    :customData="note.plugin?.config || note.custom_data"
                    :uiSchema="note.ui_schema || note.plugin?.view"
                    :disableCustomDataUpdates="true"
                    @selectNote="(id) => openNoteById(id)"
                    @update:customData="onUpdateCustomData"
                    @syncCustomData="onSyncCustomData"
                />
                <NoteAttachments
                    :attachments="note.attachments"
                    :editing="false"
                    :token="token"
                    :note-id="note.id"
                />
            </div>

            <!-- Child messages of the thread note -->
            <div
                v-for="tc in children"
                :key="tc.id"
                class="chat-message chat-message-child"
                :data-thread-note-id="tc.id"
            >
                <div class="message-meta">
                    <span
                        class="message-author clickable"
                        @click="selectChild(tc)"
                        title="Open in thread"
                        >{{ tc.title || "Untitled" }}</span
                    >
                    <span class="message-date">{{
                        fmtDateFull(tc.created_at)
                    }}</span>
                    <button
                        v-if="threadEditNoteId !== tc.id"
                        class="btn-ghost btn-sm thread-edit-button"
                        :disabled="threadSaving"
                        @click="beginThreadEdit(tc)"
                    >
                        Edit
                    </button>
                </div>
                <ThreadInlineEditor
                    v-if="threadEditNoteId === tc.id"
                    v-model:title="editTitle"
                    v-model:body="editBody"
                    :saving="threadSaving"
                    :error="threadSaveError"
                    :editing-elsewhere="threadEditingElsewhere"
                    @save="saveThreadEdit"
                    @cancel="cancelThreadEdit()"
                />
                <div
                    v-else
                    class="message-body markdown-body"
                    v-html="renderMarkdown(tc.body, tc.attachments)"
                />
                <div class="message-actions">
                    <button class="btn-ghost btn-thread" @click="selectChild(tc)">
                        → ({{ tc.child_count ?? 0 }})
                    </button>
                </div>
            </div>

            <div
                v-if="!childrenLoaded && isLazyChildren(note?.type)"
                class="chat-status"
            >
                <button class="btn-ghost btn-sm" @click="loadChildren">
                    📋 Load children
                </button>
            </div>
            <div v-else-if="childrenLoading" class="chat-status">
                Loading replies…
            </div>
            <div v-else-if="children.length === 0" class="chat-status">
                No replies yet
            </div>
        </div>
        <!-- Thread composer -->
        <div class="thread-composer">
            <div class="shortcut-anchor composer-title-anchor">
                <input
                    :ref="replyTitleRef"
                    v-model="replyTitle"
                    class="composer-title"
                    :title="getShortcutLabel('focus-thread-reply-title')"
                    placeholder="Reply title (optional — auto-generated if blank)"
                />
                <ShortcutHint
                    v-if="
                        hintsVisible &&
                        isShortcutEnabled('focus-thread-reply-title')
                    "
                    :label="getHintLabel('focus-thread-reply-title')"
                    position="top-left"
                />
            </div>
            <div class="composer-body-row shortcut-anchor">
                <textarea
                    :ref="replyBodyRef"
                    v-model="replyBody"
                    class="composer-textarea"
                    :title="getShortcutLabel('focus-thread-reply-body')"
                    placeholder="Write a reply…"
                    rows="2"
                    @input="onLinkInput('threadReply')"
                    @click="onLinkCaretMove('threadReply', $event)"
                    @keyup="onLinkCaretMove('threadReply', $event)"
                    @keydown.exact="onLinkKeydown('threadReply', $event)"
                    @scroll="onLinkScroll('threadReply')"
                    @keydown.enter.meta.exact="sendReply"
                    @keydown.enter.ctrl.exact="sendReply"
                />
                <ShortcutHint
                    v-if="
                        hintsVisible &&
                        isShortcutEnabled('focus-thread-reply-body')
                    "
                    :label="getHintLabel('focus-thread-reply-body')"
                    position="top-left"
                />
                <button
                    class="btn-primary composer-send shortcut-anchor"
                    :title="getShortcutLabel('send-thread-reply')"
                    :disabled="!canSendReply"
                    @click="sendReply"
                >
                    {{ sendingReply ? "…" : "Send" }}
                    <ShortcutHint
                        v-if="
                            hintsVisible &&
                            isShortcutEnabled('send-thread-reply')
                        "
                        :label="getHintLabel('send-thread-reply')"
                        position="top-left"
                    />
                </button>
                <NoteLinkSearchPopup
                    v-if="linkSearchVisible && linkSearchTarget === 'threadReply'"
                    :popup-style="linkPopupStyle"
                    :query="linkSearchQuery"
                    :status-message="linkSearchStatusMessage"
                    :sections="linkSearchSectionGroups"
                    :keyboard-mode="linkKeyboardMode"
                    :highlight-index="linkSearchIndex"
                    :selectable-entries="linkSelectableEntries"
                    :searching="linkSearching"
                    :results="linkSearchResults"
                    @toggle-section="toggleLinkSection"
                    @select-result="selectLinkResult"
                    @hover-index="(i) => $emit('link-hover-index', i)"
                />
            </div>
        </div>
    </aside>
</template>

<script setup>
// The thread sidebar (right pane): one note's thread — the note, its children
// as chat replies, breadcrumbs, and a reply composer. Extracted verbatim from
// NotesView.vue; all state stays in the view's composables and flows in via
// props. The [[ link-search popup state is shared with the main view
// (useNoteLinkSearch); only the popup's render lives here.
import { nextTick, ref, watch } from "vue";
import { fmtDateFull } from "../format.js";
import { renderMarkdown } from "../views/noteMarkdown.js";
import { isLazyChildren } from "../note-types/registry.js";
import ShortcutHint from "./ShortcutHint.vue";
import NoteTypeRenderer from "./NoteTypeRenderer.vue";
import NoteAttachments from "./NoteAttachments.vue";
import NoteLinkSearchPopup from "./NoteLinkSearchPopup.vue";
import ThreadInlineEditor from "./ThreadInlineEditor.vue";

const props = defineProps({
    // The note whose thread is shown
    note: { type: Object, required: true },
    token: { type: String, default: "" },
    // Inline title/body draft (owned by useThreadSidebar)
    threadEditNoteId: { type: Number, default: null },
    threadSaving: { type: Boolean, default: false },
    threadSaveError: { type: String, default: "" },
    threadEditingElsewhere: { type: Boolean, default: false },
    // Children feed
    children: { type: Array, default: () => [] },
    childrenLoading: { type: Boolean, default: false },
    childrenLoaded: { type: Boolean, default: false },
    // Breadcrumb ancestors
    ancestors: { type: Array, default: () => [] },
    // Remount key for the note-type renderer
    rendererKey: { type: Number, default: 0 },
    // Reply composer
    sendingReply: { type: Boolean, default: false },
    canSendReply: { type: Boolean, default: false },
    // Template refs owned by the parent (link-search caret tracking + shortcut
    // focus targets live in the view).
    replyTitleRef: { type: Object, default: null },
    replyBodyRef: { type: Object, default: null },
    chatFeedRef: { type: Object, default: null },
    // Shortcut hints (owned by useKeyboardShortcuts in the view)
    hintsVisible: { type: Boolean, default: false },
    getHintLabel: { type: Function, required: true },
    getShortcutLabel: { type: Function, required: true },
    isShortcutEnabled: { type: Function, required: true },
    // Link-hint overlay refresh on scroll
    onFeedScroll: { type: Function, required: true },
    // [[ link-search editor hooks (target is always "threadReply" here)
    onLinkInput: { type: Function, required: true },
    onLinkCaretMove: { type: Function, required: true },
    onLinkKeydown: { type: Function, required: true },
    onLinkScroll: { type: Function, required: true },
    // [[ link-search popup state (shared with the main view)
    linkSearchVisible: { type: Boolean, default: false },
    linkSearchTarget: { type: String, default: "" },
    linkPopupStyle: { type: Object, default: null },
    linkSearchQuery: { type: String, default: "" },
    linkSearchStatusMessage: { type: String, default: "" },
    linkSearchSectionGroups: { type: Array, default: () => [] },
    linkKeyboardMode: { type: Boolean, default: false },
    linkSearchIndex: { type: Number, default: -1 },
    linkSelectableEntries: { type: Array, default: () => [] },
    linkSearching: { type: Boolean, default: false },
    linkSearchResults: { type: Array, default: () => [] },
    toggleLinkSection: { type: Function, required: true },
    selectLinkResult: { type: Function, required: true },
    // Actions
    startThreadEdit: { type: Function, required: true },
    cancelThreadEdit: { type: Function, required: true },
    saveThreadEdit: { type: Function, required: true },
    sendReply: { type: Function, required: true },
    loadChildren: { type: Function, required: true },
    selectChild: { type: Function, required: true },
    openBreadcrumb: { type: Function, required: true },
    close: { type: Function, required: true },
    openInMain: { type: Function, required: true },
    openNoteById: { type: Function, required: true },
    // Note-type action sync is supported; view-only custom-data edits are
    // rejected explicitly by the parent rather than dropped.
    onNoteTypeSync: { type: Function, required: true },
    onNoteTypeUpdate: { type: Function, required: true },
});

defineEmits(["link-hover-index"]);

function onUpdateCustomData(data) {
    props.onNoteTypeUpdate(props.note.id, data);
}

function onSyncCustomData(data) {
    props.onNoteTypeSync(props.note.id, data);
}

const sidebarEl = ref(null);

async function beginThreadEdit(note) {
    const focusBefore = document.activeElement;
    const started = await props.startThreadEdit(note);
    if (!started) return;
    await nextTick();
    const active = document.activeElement;
    if (active && active !== focusBefore && active !== document.body) return;
    sidebarEl.value
        ?.querySelector(
            `[data-thread-note-id="${note.id}"] .thread-inline-editor .thread-edit-title`,
        )
        ?.focus();
}

watch(
    () => props.threadEditNoteId,
    async (noteID, previousID) => {
        if (previousID == null || noteID != null) return;
        await nextTick();
        const button = sidebarEl.value?.querySelector(
            `[data-thread-note-id="${previousID}"] .thread-edit-button`,
        );
        button?.focus();
    },
);

const replyTitle = defineModel("replyTitle", { type: String, default: "" });
const replyBody = defineModel("replyBody", { type: String, default: "" });
const editTitle = defineModel("editTitle", { type: String, default: "" });
const editBody = defineModel("editBody", { type: String, default: "" });
</script>

<style scoped>
/* Duplicated from NotesView.vue: generic anchor/icon-button utilities used by
   the header buttons here. */
.shortcut-anchor {
    position: relative;
}

.icon-btn {
    flex-shrink: 0;
}

.thread-edit-button {
    margin-left: auto;
    flex-shrink: 0;
}

.thread-save-error {
    margin: 0.5rem 0.75rem 0;
    color: var(--accent-amber);
    font-size: 0.75rem;
}

/* =============================================
   Thread Sidebar (right)
   ============================================= */

.thread-sidebar {
    width: 75%;
    min-width: 260px;
    background: var(--panel-bg);
    border-left: 1px solid var(--border-color);
    display: flex;
    flex-direction: column;
    overflow: hidden;
}

.thread-sidebar .chat-feed {
    flex: 1;
}

.thread-sidebar-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0.6rem 0.75rem;
    border-bottom: 1px solid var(--border-color);
    gap: 0.4rem;
}

.thread-sidebar-title {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--font-color);
    flex: 1;
    text-align: center;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.thread-breadcrumb {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    padding: 0.35rem 0.75rem;
    font-size: 0.72rem;
    border-bottom: 1px solid var(--border-color);
    gap: 0;
}

.thread-composer {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    padding: 0.5rem 0.75rem;
    border-top: 1px solid var(--border-color);
    background: var(--panel-bg);
}

@media (max-width: 767px) {
    .thread-sidebar {
        display: none;
    }

    .thread-sidebar.thread-edit-open {
        display: flex;
        position: fixed;
        inset: 0;
        z-index: 90;
        width: 100%;
        min-width: 0;
        max-width: none;
        border-left: 0;
        background: var(--body-bg);
    }
}
</style>
