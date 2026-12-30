<template>
    <div
        class="layout"
        :class="{
            mobile: isMobile,
            'has-selection': !!selected,
            'sidebar-open': mobileSidebarOpen,
        }"
    >
        <!-- Sidebar -->
        <NotesSidebar
            v-model:search-query="searchQuery"
            v-model:show-archive-chat="showArchiveChat"
            :selected="selected"
            :is-mobile="isMobile"
            :ws-connected="wsConnected"
            :ws-indicator-title="wsIndicatorTitle"
            :ws-latency="wsLatency"
            :shortcut-hints-visible="shortcutHintsVisible"
            :get-shortcut-label="getShortcutLabel"
            :get-hint-label="getHintLabel"
            :open-mastodon-note="openMastodonNote"
            :open-teleport-modal="openTeleportModal"
            :open-options="openOptions"
            :close-mobile-sidebar="closeMobileSidebar"
            :new-note="newNote"
            :register-search-input="registerSearchInput"
            :on-search-input="onSearchInput"
            :close-link-search="closeLinkSearch"
            :on-search-field-keydown="onSearchFieldKeydown"
            :searching="searching"
            :clear-search-input="clearSearchInput"
            :search-filter-summary="searchFilterSummary"
            :search-status-message="searchStatusMessage"
            :search-type-picker-visible="searchTypePickerVisible"
            :set-search-types="setSearchTypes"
            :all-search-type-values="allSearchTypeValues"
            :type-options="typeOptions"
            :search-selected-types="searchSelectedTypes"
            :toggle-search-type="toggleSearchType"
            :has-sidebar-search="hasSidebarSearch"
            :search-section-groups="searchSectionGroups"
            :search-keyboard-mode="searchKeyboardMode"
            :highlighted-index="highlightedIndex"
            :search-selectable-entries="searchSelectableEntries"
            :toggle-search-section="toggleSearchSection"
            :select-search-result="selectSearchResult"
            :search-error="searchError"
            :search-results="searchResults"
            :root-notes="rootNotes"
            :select-note="selectNote"
            :loading="loading"
            :load-error="loadError"
        />

        <!-- Editor / Chat Pane -->
        <main class="editor-pane" @scroll="scheduleLinkHintRefresh">
            <template v-if="selected">
                <!-- Header bar -->
                <div class="editor-header">
                    <button type="button" class="btn-ghost mobile-back-btn" @click="openMobileSidebar" aria-label="Menu">☰</button>
                    <div
                        v-if="isEditing"
                        class="shortcut-anchor title-input-anchor"
                    >
                            <input
                                ref="editTitleInput"
                                v-model="editTitle"
                                class="title-input"
                                :title="getShortcutLabel('focus-note-title')"
                                placeholder="Note title (leave blank to auto-generate)"
                                @input="dirty = true"
                            />
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('focus-note-title')
                                "
                                :label="getHintLabel('focus-note-title')"
                                position="top-left"
                            />
                        </div>
                        <h2 v-else class="title-display">
                            {{ selected.title || "Untitled" }}
                        </h2>
                        <div v-if="isEditing" class="type-row">
                            <span class="parent-label">Type:</span>
                            <select
                                v-model="noteType"
                                class="type-select"
                                @change="onTypeChange()"
                            >
                                <option
                                    v-for="opt in editableTypeOptions"
                                    :key="opt.value"
                                    :value="opt.value"
                                >
                                    {{ opt.label }}
                                </option>
                            </select>
                        </div>
                        <div v-if="isEditing" class="tag-row">
                            <span class="parent-label">Tags:</span>
                            <div class="tag-list">
                                <span
                                    v-for="(tag, i) in editTags"
                                    :key="i"
                                    class="tag-chip"
                                >
                                    {{ tag }}
                                    <button
                                        class="tag-remove"
                                        @click="
                                            editTags.splice(i, 1);
                                            dirty = true;
                                        "
                                        title="Remove tag"
                                    >
                                        ×
                                    </button>
                                </span>
                                <div class="tag-input-wrapper">
                                    <input
                                        v-model="tagSearch"
                                        class="tag-input"
                                        placeholder="Add tag…"
                                        @input="onTagInput()"
                                        @keydown.enter.prevent="
                                            addTagFromSearch()
                                        "
                                        @keydown.backspace="onTagBackspace()"
                                        @keydown.escape="tagOptions = []"
                                        @focus="onTagInput()"
                                    />
                                    <div
                                        v-if="tagOptions.length > 0"
                                        class="tag-dropdown"
                                    >
                                        <div
                                            v-for="(opt, i) in tagOptions"
                                            :key="opt"
                                            class="tag-dropdown-item"
                                            @click="addTag(opt)"
                                            :ref="
                                                (el) => {
                                                    if (el) el._tagIndex = i;
                                                }
                                            "
                                        >
                                            {{ opt }}
                                        </div>
                                    </div>
                                </div>
                            </div>
                        </div>
                        <div v-if="selected.id" class="tag-row auto-tags">
                            <span class="parent-label">Auto Tags:</span>
                            <div class="tag-list auto-tag-list">
                                <span
                                    v-for="tag in selected.auto_tags || []"
                                    :key="tag"
                                    class="tag-chip auto-tag-chip"
                                >
                                    {{ tag }}
                                </span>
                                <span
                                    v-if="
                                        (!selected.auto_tags ||
                                            selected.auto_tags.length === 0) &&
                                        !autoTagsRefreshing
                                    "
                                    class="tag-hint"
                                >
                                    No auto tags yet.
                                </span>
                                <button
                                    type="button"
                                    class="btn-ghost auto-tag-refresh-btn"
                                    :disabled="
                                        dirty || saving || autoTagsRefreshing
                                    "
                                    @click="refreshAutoTags()"
                                >
                                    {{
                                        autoTagsRefreshing
                                            ? "Refreshing…"
                                            : "Refresh"
                                    }}
                                </button>
                                <span
                                    v-if="dirty"
                                    class="tag-hint auto-tag-hint"
                                >
                                    Save first to refresh from unsaved edits.
                                </span>
                                <span
                                    v-else-if="autoTagsInfo"
                                    class="tag-hint auto-tag-hint"
                                >
                                    {{ autoTagsInfo }}
                                </span>
                                <span
                                    v-if="autoTagsError"
                                    class="save-error auto-tag-error"
                                >
                                    {{ autoTagsError }}
                                </span>
                            </div>
                        </div>
                        <div v-if="isEditing" class="parent-row">
                            <span class="parent-label">Parent:</span>
                            <div class="parent-picker-wrapper">
                                <input
                                    v-model="parentSearch"
                                    class="parent-input"
                                    placeholder="Search parent…"
                                    @focus="showParentPicker = true"
                                    @input="onParentSearchInput()"
                                    @keydown="onParentFieldKeydown"
                                />
                                <button
                                    v-if="selected.parent_id"
                                    class="btn-ghost parent-clear-btn"
                                    title="Remove parent"
                                    @click="clearParent()"
                                >
                                    ✕
                                </button>
                                <div
                                    v-if="
                                        showParentPicker &&
                                        (parentSearchActive ||
                                            parentOptions.length > 0 ||
                                            parentSearching)
                                    "
                                    class="parent-dropdown"
                                >
                                    <div
                                        v-if="parentSearchStatusMessage"
                                        class="parent-dropdown-status"
                                    >
                                        {{ parentSearchStatusMessage }}
                                    </div>
                                    <template
                                        v-for="section in parentSectionGroups"
                                        :key="section.key"
                                    >
                                                                        <button
                                                                            type="button"
                                                                            class="parent-dropdown-section-label"
                                                                            :class="{
                                                                                collapsed: section.collapsed,
                                                                                highlighted:
                                                                                    parentKeyboardMode &&
                                                                                    parentHighlightedIndex >= 0 &&
                                                                                    parentSelectableEntries[
                                                                                        parentHighlightedIndex
                                                                                    ]?.kind === 'section' &&
                                                                                    parentSelectableEntries[
                                                                                        parentHighlightedIndex
                                                                                    ]?.key === section.key,
                                                                            }"
                                                                            @click="toggleParentSearchSection(section.key)"
                                                                        >
                                            <span class="parent-dropdown-section-heading">
                                                <span class="parent-dropdown-caret">{{
                                                    section.collapsed ? '▸' : '▾'
                                                }}</span>
                                                <span>{{ section.label }}</span>
                                            </span>
                                            <span class="parent-dropdown-section-count">{{
                                                section.items.length
                                            }}</span>
                                        </button>
                                        <template v-for="item in section.items" :key="item.key">
                                        <div
                                            v-if="!section.collapsed"
                                            class="parent-dropdown-item"
                                            :class="{
                                                highlighted:
                                                    parentKeyboardMode &&
                                                    parentHighlightedIndex >= 0 &&
                                                    parentSelectableEntries[
                                                        parentHighlightedIndex
                                                    ]?.kind === 'result' &&
                                                    parentSelectableEntries[
                                                        parentHighlightedIndex
                                                    ]?.item?.key === item.key,
                                            }"
                                            @click="selectParent(item.result)"
                                            @mouseenter="
                                                parentHighlightedIndex =
                                                    item.flatIndex
                                            "
                                        >
                                            <span class="parent-dropdown-title-row">
                                                <span class="parent-dropdown-title">{{
                                                    item.result.title ||
                                                    "Untitled"
                                                }}</span>
                                                <span
                                                    v-if="
                                                        item.result.type &&
                                                        item.result.type !==
                                                            'standard'
                                                    "
                                                    class="search-result-type"
                                                >
                                                    {{
                                                        noteTypeLabel(
                                                            item.result.type,
                                                            typeOptions,
                                                        )
                                                    }}
                                                </span>
                                            </span>
                                            <span
                                                v-if="item.result.path"
                                                class="parent-dropdown-meta"
                                                >{{ item.result.path }}</span
                                            >
                                            <span
                                                v-if="
                                                    item.result.tags &&
                                                    item.result.tags.length
                                                "
                                                class="parent-dropdown-meta"
                                                >{{
                                                    formatSearchTags(
                                                        item.result.tags,
                                                    )
                                                }}</span
                                            >
                                        </div>
                                        </template>
                                    </template>
                                    <div
                                        v-if="
                                            parentSearchActive &&
                                            parentSearch.trim() &&
                                            !parentSearching &&
                                            parentOptions.length === 0
                                        "
                                        class="parent-dropdown-item muted"
                                    >
                                        No matching parent notes
                                    </div>
                                </div>
                            </div>
                        </div>
                        <div v-if="ancestors.length" class="breadcrumb-trail">
                            <span
                                v-for="(anc, i) in ancestors"
                                :key="anc.id"
                                class="breadcrumb-seg"
                                :class="{
                                    'breadcrumb-current':
                                        i === ancestors.length - 1,
                                }"
                                @click="selectBreadcrumb(anc)"
                                >{{ anc.title || "Untitled"
                                }}<span
                                    v-if="i < ancestors.length - 1"
                                    class="breadcrumb-colon"
                                    >:</span
                                ></span
                            >
                        </div>
                    <div class="editor-actions">
                        <button
                            class="btn-ghost shortcut-anchor"
                            :title="getShortcutLabel('toggle-edit')"
                            @click="toggleEdit"
                        >
                            {{ isEditing ? "🖉 View" : "✎ Edit" }}
                            <ShortcutHint
                                v-if="shortcutHintsVisible"
                                :label="getHintLabel('toggle-edit')"
                            />
                        </button>
                        <div v-if="editingElsewhere" class="edit-sync-banner"
                            >✍ Editing on another device</div
                        >
                        <button
                            class="btn-amber btn-child shortcut-anchor"
                            :title="getShortcutLabel('new-child-note')"
                            @click="newChildNote"
                        >
                            + Child
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('new-child-note')
                                "
                                :label="getHintLabel('new-child-note')"
                            />
                        </button>
                        <button
                            class="btn-ghost shortcut-anchor"
                            :title="getShortcutLabel('attach-file')"
                            @click="onAttachFile"
                            :disabled="!selected?.id"
                        >
                            📎 Attach
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('attach-file')
                                "
                                :label="getHintLabel('attach-file')"
                            />
                        </button>
                        <button
                            class="btn-primary shortcut-anchor"
                            :title="getShortcutLabel('save-note')"
                            :disabled="!dirty || saving"
                            @click="save"
                        >
                            {{ saving ? "Saving…" : "Save" }}
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('save-note')
                                "
                                :label="getHintLabel('save-note')"
                            />
                        </button>
                        <button
                            class="btn-ghost shortcut-anchor"
                            :class="{ active: showHistory }"
                            :title="getShortcutLabel('toggle-history')"
                            @click="toggleHistory"
                        >
                            History
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('toggle-history')
                                "
                                :label="getHintLabel('toggle-history')"
                            />
                        </button>
                        <button
                            class="btn-ghost pin-editor-btn shortcut-anchor"
                            :class="{ pinned: selected?.pinned }"
                            :title="getShortcutLabel('toggle-pin')"
                            @click="togglePin(selected)"
                        >
                            📌
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('toggle-pin')
                                "
                                :label="getHintLabel('toggle-pin')"
                            />
                        </button>
                        <button
                            class="btn-ghost pin-editor-btn"
                            :class="{ 'high-private': selected?.high_private }"
                            :title="
                                selected?.high_private
                                    ? 'Highly private — remote LLM providers never read this note (click to clear)'
                                    : 'Mark as highly private — remote LLM providers will never read this note'
                            "
                            @click="toggleHighPrivate(selected)"
                        >
                            🔒
                        </button>
                        <button
                            class="btn-danger shortcut-anchor"
                            :title="getShortcutLabel('delete-note')"
                            @click="confirmDelete"
                        >
                            Delete
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('delete-note')
                                "
                                :label="getHintLabel('delete-note')"
                            />
                        </button>
                    </div>
                </div>
                <p v-if="saveError" class="save-error">{{ saveError }}</p>
                <p v-else-if="liveRefreshPending" class="save-info">
                    A newer version of this note is available. Save or leave
                    this note to refresh it.
                </p>

                <!-- Chat Feed -->
                <div
                    ref="mainChatFeedEl"
                    class="chat-feed"
                    @scroll="scheduleLinkHintRefresh"
                >
                    <!-- Root message: the selected note -->
                    <div class="chat-message chat-message-root">
                        <div class="message-meta">
                            <span class="message-author">{{
                                selected.title || "Untitled"
                            }}</span>
                            <span class="message-date">{{
                                fmtDateFull(selected.created_at)
                            }}</span>
                            <span class="message-badge">root</span>
                        </div>
                        <div class="message-body">
                            <div
                                v-if="isEditing"
                                ref="bodyEditorWrapper"
                                class="body-textarea-wrapper"
                            >
                                <MonacoEditor
                                    ref="monacoBody"
                                    class="body-monaco"
                                    :model-value="editBody"
                                    language="markdown"
                                    placeholder="Write your note here… (drag files here)"
                                    :title="getShortcutLabel('focus-note-body')"
                                    :intercept-key="interceptMonacoBodyKey"
                                    @update:model-value="onMonacoBodyChange"
                                    @cursor-moved="onLinkEditorCaretMove('body')"
                                    @scrolled="onLinkEditorScroll('body')"
                                    @paste-files="onBodyPaste"
                                    @drop-files="onBodyDrop"
                                />
                                <ShortcutHint
                                    v-if="
                                        shortcutHintsVisible &&
                                        isShortcutEnabled('focus-note-body')
                                    "
                                    :label="getHintLabel('focus-note-body')"
                                    position="top-left"
                                />
                                <!-- [[ Link search popup -->
                            <NoteLinkSearchPopup
                                v-if="linkSearchVisible && linkSearchTarget === 'body'"
                                :popup-style="linkPopupStyle"
                                :query="linkSearchQuery"
                                :status-message="linkSearchStatusMessage"
                                :sections="linkSearchSectionGroups"
                                :keyboard-mode="linkKeyboardMode"
                                :highlight-index="linkSearchIndex"
                                :selectable-entries="linkSelectableEntries"
                                :searching="linkSearching"
                                :results="linkSearchResults"
                                @toggle-section="toggleLinkSearchSection"
                                @select-result="selectLinkResult"
                                @hover-index="(i) => (linkSearchIndex = i)"
                            />
                            </div>
                            <div
                                v-else
                                class="body-rendered markdown-body"
                                v-html="renderedBody"
                            />
                        </div>
                        <NoteTypeRenderer
                            v-if="selected"
                            :key="selectedRendererKey"
                            :note="selected"
                            :token="token"
                            :editing="isEditing"
                            :dirty="dirty"
                            :customData="customData"
                            :uiSchema="
                                selected.ui_schema || selected.plugin?.view
                            "
                            :actionError="saveError"
                            @selectNote="(id) => selectNoteById(id)"
                            @update:customData="
                                (d) => {
                                    customData = d;
                                    dirty = true;
                                }
                            "
                            @syncCustomData="
                                (d) => {
                                    customData = d;
                                }
                            "
                            @import:recipes="importRecipes"
                        />
                        <NoteAttachments
                            :attachments="selected.attachments"
                            :editing="isEditing"
                            :token="token"
                            :note-id="selected.id"
                            @remove="removeAttachment"
                        />
                    </div>

                    <!-- Child messages (direct children of the selected note) -->
                    <div
                        v-for="child in children"
                        :key="child.id"
                        class="chat-message chat-message-child"
                    >
                        <div class="message-meta">
                            <span
                                class="message-author clickable"
                                @click="selectNote(child)"
                                title="Open in main view"
                                >{{ child.title || "Untitled" }}</span
                            >
                            <span class="message-date">{{
                                fmtDateFull(child.created_at)
                            }}</span>
                        </div>
                        <div
                            class="message-body markdown-body"
                            v-html="renderMarkdown(child.body, child.attachments)"
                        />
                        <div class="message-actions">
                            <button
                                class="btn-ghost btn-thread"
                                @click="selectNoteFromChild(child)"
                            >
                                → ({{ child.child_count ?? 0 }})
                            </button>
                        </div>
                    </div>

                    <!-- Children loading / empty state -->
                    <div
                        v-if="
                            !childrenLoaded &&
                            isLazyChildren(selected?.type) &&
                            selected.id
                        "
                        class="chat-status"
                    >
                        <button
                            class="btn-ghost btn-sm"
                            @click="loadChildren(selected.id)"
                        >
                            📋 Load children
                        </button>
                    </div>
                    <div v-else-if="childrenLoading" class="chat-status">
                        Loading replies…
                    </div>
                    <div
                        v-else-if="children.length === 0 && selected.id"
                        class="chat-status"
                    >
                        No replies yet
                    </div>

                    <!-- History section (inline toggle) -->
                    <div v-if="showHistory" class="chat-history-section">
                        <div class="history-header">
                            <span>Edit History</span>
                            <button
                                class="btn-ghost icon-btn"
                                @click="showHistory = false"
                            >
                                ✕
                            </button>
                        </div>
                        <div v-if="historyLoading" class="history-empty">
                            Loading…
                        </div>
                        <div
                            v-else-if="history.length === 0"
                            class="history-empty"
                        >
                            No history yet
                        </div>
                        <div
                            v-else
                            v-for="entry in history"
                            :key="entry.id"
                            class="history-entry"
                            @click="restoreBody(entry.body)"
                        >
                            <span class="history-date">{{
                                fmtDateFull(entry.created_at)
                            }}</span>
                            <pre class="history-preview"
                                >{{ entry.body.slice(0, 120)
                                }}{{ entry.body.length > 120 ? "…" : "" }}</pre
                            >
                        </div>
                    </div>
                </div>

                <!-- Chat Composer (quick reply) -->
                <div class="chat-composer">
                    <div class="shortcut-anchor composer-title-anchor">
                        <input
                            ref="newReplyTitleInput"
                            v-model="newReplyTitle"
                            class="composer-title"
                            :title="getShortcutLabel('focus-reply-title')"
                            placeholder="Reply title (optional — auto-generated if blank)"
                            @keydown.enter.exact="sendReply"
                        />
                        <ShortcutHint
                            v-if="
                                shortcutHintsVisible &&
                                isShortcutEnabled('focus-reply-title')
                            "
                            :label="getHintLabel('focus-reply-title')"
                            position="top-left"
                        />
                    </div>
                    <div class="composer-body-row shortcut-anchor">
                        <textarea
                            ref="newReplyTextarea"
                            v-model="newReplyBody"
                            class="composer-textarea"
                            :title="getShortcutLabel('focus-reply-body')"
                            placeholder="Write a reply…"
                            rows="2"
                            @input="onLinkEditorInput('reply')"
                            @click="onLinkEditorCaretMove('reply', $event)"
                            @keyup="onLinkEditorCaretMove('reply', $event)"
                            @keydown.exact="onLinkEditorKeydown('reply', $event)"
                            @scroll="onLinkEditorScroll('reply')"
                            @keydown.enter.meta.exact="sendReply"
                            @keydown.enter.ctrl.exact="sendReply"
                        />
                        <ShortcutHint
                            v-if="
                                shortcutHintsVisible &&
                                isShortcutEnabled('focus-reply-body')
                            "
                            :label="getHintLabel('focus-reply-body')"
                            position="top-left"
                        />
                        <button
                            class="btn-primary composer-send shortcut-anchor"
                            :title="getShortcutLabel('send-reply')"
                            :disabled="!canSendReply"
                            @click="sendReply"
                        >
                            {{ sendingReply ? "…" : "Send" }}
                            <ShortcutHint
                                v-if="
                                    shortcutHintsVisible &&
                                    isShortcutEnabled('send-reply')
                                "
                                :label="getHintLabel('send-reply')"
                                position="top-left"
                            />
                        </button>
                        <NoteLinkSearchPopup
                            v-if="linkSearchVisible && linkSearchTarget === 'reply'"
                            :popup-style="linkPopupStyle"
                            :query="linkSearchQuery"
                            :status-message="linkSearchStatusMessage"
                            :sections="linkSearchSectionGroups"
                            :keyboard-mode="linkKeyboardMode"
                            :highlight-index="linkSearchIndex"
                            :selectable-entries="linkSelectableEntries"
                            :searching="linkSearching"
                            :results="linkSearchResults"
                            @toggle-section="toggleLinkSearchSection"
                            @select-result="selectLinkResult"
                            @hover-index="(i) => (linkSearchIndex = i)"
                        />
                    </div>
                </div>

                <!-- Related notes: semantic neighbors, resurfaced -->
                <div
                    v-if="relatedNotes.length"
                    class="related-notes-panel"
                >
                    <div class="related-notes-label">Related notes</div>
                    <div class="related-notes-chips">
                        <button
                            v-for="rel in relatedNotes"
                            :key="rel.id"
                            class="related-chip"
                            :title="rel.path || rel.title"
                            @click="selectNoteById(rel.id)"
                        >
                            <span class="related-title">{{
                                rel.title || "Untitled"
                            }}</span>
                            <span
                                v-if="rel.high_private"
                                class="related-lock"
                                >🔒</span
                            >
                        </button>
                    </div>
                </div>
            </template>
            <div v-else class="no-selection">
                <p>Select a note or create a new one</p>
            </div>
        </main>

        <!-- Thread Sidebar (right) -->
        <ThreadSidebar
            v-if="threadNote"
            :note="threadNote"
            :token="token"
            :children="threadChildren"
            :children-loading="threadChildrenLoading"
            :children-loaded="threadChildrenLoaded"
            :ancestors="threadAncestors"
            :renderer-key="threadRendererKey"
            v-model:edit-title="threadEditTitle"
            v-model:edit-body="threadEditBody"
            :thread-edit-note-id="threadEditNoteID"
            :thread-saving="threadSaving"
            :thread-save-error="threadSaveError"
            :thread-editing-elsewhere="threadEditingElsewhere"
            v-model:reply-title="threadReplyTitle"
            v-model:reply-body="threadReplyBody"
            :sending-reply="threadSendingReply"
            :can-send-reply="canSendThreadReply"
            :reply-title-ref="threadReplyTitleInput"
            :reply-body-ref="threadReplyTextarea"
            :chat-feed-ref="threadChatFeedEl"
            :hints-visible="shortcutHintsVisible"
            :get-hint-label="getHintLabel"
            :get-shortcut-label="getShortcutLabel"
            :is-shortcut-enabled="isShortcutEnabled"
            :on-feed-scroll="scheduleLinkHintRefresh"
            :on-link-input="onLinkEditorInput"
            :on-link-caret-move="onLinkEditorCaretMove"
            :on-link-keydown="onLinkEditorKeydown"
            :on-link-scroll="onLinkEditorScroll"
            :link-search-visible="linkSearchVisible"
            :link-search-target="linkSearchTarget"
            :link-popup-style="linkPopupStyle"
            :link-search-query="linkSearchQuery"
            :link-search-status-message="linkSearchStatusMessage"
            :link-search-section-groups="linkSearchSectionGroups"
            :link-keyboard-mode="linkKeyboardMode"
            :link-search-index="linkSearchIndex"
            :link-selectable-entries="linkSelectableEntries"
            :link-searching="linkSearching"
            :link-search-results="linkSearchResults"
            :toggle-link-section="toggleLinkSearchSection"
            :select-link-result="selectLinkResult"
            @link-hover-index="(i) => (linkSearchIndex = i)"
            :start-thread-edit="startThreadEdit"
            :cancel-thread-edit="cancelThreadEdit"
            :save-thread-edit="saveThreadEdit"
            :send-reply="sendThreadReply"
            :load-children="loadThreadChildren"
            :select-child="selectThreadChild"
            :open-breadcrumb="openThreadSidebar"
            :close="closeThreadSidebar"
            :open-in-main="selectNote"
            :open-note-by-id="selectNoteById"
            :on-note-type-sync="syncThreadCustomData"
            :on-note-type-update="rejectThreadCustomDataUpdate"
        />

        <!-- Delete confirm modal -->
        <div
            v-if="showDeleteModal"
            class="modal-overlay"
            @click.self="showDeleteModal = false"
        >
            <div class="modal">
                <p>
                    Delete <strong>{{ selected?.title || "this note" }}</strong
                    >?
                </p>
                <div class="modal-actions">
                    <button
                        class="btn-ghost shortcut-anchor"
                        :title="getShortcutLabel('cancel-delete')"
                        @click="showDeleteModal = false"
                    >
                        Cancel
                        <ShortcutHint
                            v-if="
                                shortcutHintsVisible &&
                                isShortcutEnabled('cancel-delete')
                            "
                            :label="getHintLabel('cancel-delete')"
                        />
                    </button>
                    <button
                        class="btn-danger shortcut-anchor"
                        :title="getShortcutLabel('confirm-delete')"
                        :disabled="deleting"
                        @click="doDelete"
                    >
                        {{ deleting ? "Deleting…" : "Delete" }}
                        <ShortcutHint
                            v-if="
                                shortcutHintsVisible &&
                                isShortcutEnabled('confirm-delete')
                            "
                            :label="getHintLabel('confirm-delete')"
                        />
                    </button>
                </div>
            </div>
        </div>

        <LinkHintOverlay
            v-if="linkHintMode"
            :items="linkHintEntries"
            :typedBuffer="linkHintTyped"
        />
        <KeyboardShortcutsHelpModal v-model="showHotkeys" :items="hotkeys" />

        <!-- Archive chat (RAG over your own notes) -->
        <ArchiveChatModal
            v-if="showArchiveChat"
            :token="token"
            @select-note="onChatSelectNote"
            @close="showArchiveChat = false"
        />

        <!-- Upload modal -->
        <UploadModal
            :visible="showUploadModal"
            :note-id="selected?.id"
            :token="token"
            @close="showUploadModal = false"
            @uploaded="onChunkedUploadComplete"
        />

        <!-- Upload progress panel -->
        <UploadProgress />
    </div>
</template>

<script setup>
import {
    ref,
    computed,
    defineAsyncComponent,
    onMounted,
    onUnmounted,
    watch,
} from "vue";
import { useRelatedNotes } from "../composables/useRelatedNotes.js";
import { useMobileLayout } from "../composables/useMobileLayout.js";
import { useNoteChildren } from "../composables/useNoteChildren.js";
import { useNoteHistory } from "../composables/useNoteHistory.js";
import {
    renderEditorPreview,
    renderMarkdown,
} from "./noteMarkdown.js";
import {
    fetchNotes,
    fetchNote,
    createNote,
    updateNote,
    updateNoteContent,
    deleteNote,
    fetchNoteHistory,
    fetchChildren,
    fetchAncestors,
    streamSearchNotes,
    setNotePin,
    setNotePrivacy,
    fetchRelatedNotes,
    fetchTags,
    generateAutoTags,
    pluginActionV2,
} from "../api.js";
import { sendLiveMessage } from "../liveEvents.js";
import NoteTypeRenderer from "../components/NoteTypeRenderer.vue";
import NotesSidebar from "../components/NotesSidebar.vue";
import NoteAttachments from "../components/NoteAttachments.vue";
import ShortcutHint from "../components/ShortcutHint.vue";
import LinkHintOverlay from "../components/LinkHintOverlay.vue";
import NoteLinkSearchPopup from "../components/NoteLinkSearchPopup.vue";
import ThreadSidebar from "../components/ThreadSidebar.vue";
import KeyboardShortcutsHelpModal from "../components/KeyboardShortcutsHelpModal.vue";
import UploadModal from "../components/UploadModal.vue";
import UploadProgress from "../components/UploadProgress.vue";
import ArchiveChatModal from "../components/ArchiveChatModal.vue";
import { useUploadQueue } from "../composables/useUploadQueue.js";
import { openTeleportModal } from "../device/teleport.js";
import {
    deleteAttachment,
} from "../api.js";
import {
    getTypeOptions,
    getNoteTypeOrDefault,
    getDefaultChildType,
    isLazyChildren,
    fetchAndMergeManifests,
} from "../note-types/registry.js";
import { createNotesViewShortcutDefinitions } from "./notesViewShortcuts.js";
import {
    isEditableElement,
    useKeyboardShortcuts,
} from "../composables/useKeyboardShortcuts.js";
import {
    formatSearchTags,
    noteTypeLabel,
} from "./notesViewSearch.js";
import { useNoteEditor } from "../composables/useNoteEditor.js";
import { fmtDateFull } from "../format.js";
import { useNoteTags } from "../composables/useNoteTags.js";
import { useReplyComposer } from "../composables/useReplyComposer.js";
import { useThreadSidebar } from "../composables/useThreadSidebar.js";
import { useAttachmentUploads } from "../composables/useAttachmentUploads.js";
import { useNoteUrlSync } from "../composables/useNoteUrlSync.js";
import { useNoteSearch } from "../composables/useNoteSearch.js";
import { useParentSearch } from "../composables/useParentSearch.js";
import { useSearchListKeyboard } from "../composables/useSearchListKeyboard.js";
import {
    createMonacoLinkTarget,
    createTextareaLinkTarget,
    useNoteLinkSearch,
} from "../composables/useNoteLinkSearch.js";
import { useNotesLiveSync } from "../composables/useNotesLiveSync.js";
import { useNoteRefresh } from "../composables/useNoteRefresh.js";
// Monaco is a heavy dependency: load it lazily so it lands in its own chunk.
const MonacoEditor = defineAsyncComponent(
    () => import("../components/MonacoEditor.vue"),
);

const props = defineProps({
    token: String,
    wsConnected: Boolean,
    wsLatency: Number,
    wsLatencyDetail: Object,
});

const wsIndicatorTitle = computed(() => {
    if (!props.wsConnected) return "Disconnected";
    if (props.wsLatency == null) return "Connected";
    const parts = [`RTT ${props.wsLatency} ms`];
    if (props.wsLatencyDetail?.serverProcessingMs != null) {
        parts.push(`server ${props.wsLatencyDetail.serverProcessingMs} ms`);
    }
    return `Connected (${parts.join(", ")})`;
});
const emit = defineEmits(["logout", "navigate-options"]);

// API token as a ref so composables can read it reactively.
const tokenRef = computed(() => props.token);

const notes = ref([]);
const loading = ref(false);

// Note-type options from the registry (single source of truth)
const typeOptions = getTypeOptions();

// ── Note editor core (selected note, editable fields, save) ──
const editor = useNoteEditor({
    token: tokenRef,
    typeOptions,
    notes,
    updateNote,
    updateNoteContent,
    createNote,
    loadNotes,
    refreshHistoryAfterSave: async (noteId) => {
        if (showHistory.value) await loadHistory(noteId);
    },
    afterSave: (updated) => {
        populateParentSearch(updated);
        loadChildren(updated.id);
        loadAncestors(updated.id);
        pushURL();
    },
    hydrateTags: (detail) => hydrateTags(detail),
    onNoteApplied: () => {
        liveRefreshPending.value = false;
    },
});
const {
    selected,
    editTitle,
    editTags,
    editBody,
    noteType,
    customData,
    dirty,
    saving,
    saveError,
    isEditing,
    selectedRendererKey,
    editableTypeOptions,
    applySelectedDetail,
    toggleEdit,
    onTypeChange,
    hasUnsavedSelectedChanges,
    confirmLeaveCurrentNote: confirmLeaveSelectedNote,
    ensureSelectedNoteSaved,
    save,
    saveReplacedPlaceholder,
} = editor;
const editTitleInput = ref(null);
const searchInputEl = ref(null);

function registerSearchInput(el) {
    searchInputEl.value = el;
}
const monacoBody = ref(null);
const bodyEditorWrapper = ref(null);
const newReplyTitleInput = ref(null);
const newReplyTextarea = ref(null);
const threadReplyTitleInput = ref(null);
const threadReplyTextarea = ref(null);
const mainChatFeedEl = ref(null);
const threadChatFeedEl = ref(null);

// Tags (manual + auto) for the selected note
const {
    tagSearch,
    tagOptions,
    autoTagsRefreshing,
    autoTagsError,
    autoTagsInfo,
    hydrateTags,
    resetTags,
    onTagInput,
    addTag,
    addTagFromSearch,
    onTagBackspace,
    refreshAutoTags,
} = useNoteTags({
    token: tokenRef,
    selected,
    dirty,
    saving,
    editTags,
    fetchTags,
    generateAutoTags,
});

// Upload queue composable + upload modal
const { enqueueMultipleInline, resumeStoredUploads, active: activeUploads } = useUploadQueue();
const showUploadModal = ref(false);

// --- Composable wiring (extracted responsibilities) ---
const { isMobile, mobileSidebarOpen, openMobileSidebar, closeMobileSidebar } =
    useMobileLayout();
const { children, childrenLoading, childrenLoaded, loadChildren } =
    useNoteChildren({ token: tokenRef, fetchChildren });
const {
    showHistory,
    history,
    historyLoading,
    toggleHistory,
    loadHistory,
    clearHistory,
    restoreBody,
} = useNoteHistory({
    token: tokenRef,
    selected,
    editBody,
    dirty,
    fetchNoteHistory,
});
const { relatedNotes, loadRelated } = useRelatedNotes({
    token: tokenRef,
    fetchRelatedNotes,
});

// Quick-reply composer under the selected note (creates child notes)
const {
    newReplyTitle,
    newReplyBody,
    sendingReply,
    canSendReply,
    sendReply,
} = useReplyComposer({
    token: tokenRef,
    selected,
    dirty,
    save,
    saveError,
    children,
    childrenLoaded,
    loadNotes,
    createNote,
});

// Thread sidebar (right pane): thread view + reply composer + Ctrl-double-tap
const {
    threadNote,
    threadRendererKey,
    threadChildren,
    threadChildrenLoading,
    threadChildrenLoaded,
    threadAncestors,
    threadReplyTitle,
    threadReplyBody,
    threadSendingReply,
    canSendThreadReply,
    threadEditNoteID,
    threadEditTitle,
    threadEditBody,
    threadEditActive,
    threadDirty,
    threadSaving,
    threadSaveError,
    hasUnsavedThreadChanges,
    confirmLeaveThread,
    startThreadEdit,
    cancelThreadEdit,
    saveThreadEdit,
    applyThreadDetail,
    syncThreadCustomData,
    rejectThreadCustomDataUpdate,
    loadThreadChildren,
    openThreadSidebar,
    closeThreadSidebar,
    sendThreadReply,
    selectThreadChild,
    onThreadSidebarCtrlKeyDown,
    onThreadSidebarCtrlKeyUp,
    onThreadSidebarCtrlBlur,
} = useThreadSidebar({
    token: tokenRef,
    fetchNote,
    fetchChildren,
    fetchAncestors,
    createNote,
    updateNoteContent,
    loadNotes,
    afterThreadSave,
    onCustomDataSync: (noteID, data) => {
        if (selected.value?.id === noteID) {
            // Action sync is persisted server-side; never mark the main editor
            // dirty or mutate the selected note's plugin object.
            customData.value = data;
        }
    },
    children,
    saveError,
    selectNote,
    linkHintActive: () => linkHintMode.value,
    hideHints: () => hideHintOverlay?.(),
    pushURL: () => pushURL(),
});

function confirmLeaveCurrentNote() {
    return confirmLeaveSelectedNote() && confirmLeaveThread();
}

async function afterThreadSave(updated) {
    if (selected.value?.id === updated.id && !dirty.value) {
        applySelectedDetail(updated);
    }
    populateParentSearch(updated);
    if (
        selected.value &&
        (selected.value.id === updated.id ||
            selected.value.id === updated.parent_id)
    ) {
        loadChildren(selected.value.id);
        loadAncestors(selected.value.id);
        if (showHistory.value) await loadHistory(selected.value.id);
    }
    pushURL();
}

// File attachments: attach modal, drag-drop/paste inline uploads, removal
const {
    onAttachFile,
    onChunkedUploadComplete,
    onBodyDrop,
    onBodyPaste,
    removeAttachment,
    applyInlineUploadResolution,
} = useAttachmentUploads({
    token: tokenRef,
    selected,
    threadNote,
    editBody,
    saving,
    saveError,
    showUploadModal,
    ensureSelectedNoteSaved,
    saveReplacedPlaceholder,
    insertAtCursor,
    enqueueMultipleInline,
    deleteAttachment,
});

function insertAtCursor(text) {
    const editor = monacoBody.value;
    if (!editor) {
        // Editor not mounted yet (shouldn't normally happen while editing):
        // fall back to appending.
        if (!text) return;
        editBody.value += text;
        dirty.value = true;
        return;
    }
    editor.insertAtCursor(text);
    dirty.value = true;
}

// Monaco note body: v-model sync + dirty marking + [[ link-search triggers.
// Every content change (user typing, link insertion, snippet inserts) flows
// through here.
function onMonacoBodyChange(value) {
    if (value === editBody.value) return;
    editBody.value = value;
    dirty.value = true;
    onLinkEditorInput("body");
}

// Keys the [[ link-search popup owns while it is open over the Monaco body.
// Mirrors the old textarea keydown semantics: the global window-capture
// shortcuts act first (they preventDefault when they handle a key); Monaco's
// own command dispatch must then be blocked, because it ignores an already
// preventDefault'ed event.
function interceptMonacoBodyKey(event) {
    if (event.altKey || event.ctrlKey || event.metaKey) return false;
    if (!linkSearchVisible.value || linkSearchTarget.value !== "body") {
        return false;
    }
    switch (event.key) {
        case "ArrowDown":
        case "ArrowUp":
        case "Enter":
        case "Escape":
            onLinkEditorKeydown("body", event);
            return event.defaultPrevented;
        case "ArrowLeft":
        case "ArrowRight":
            return Boolean(onLinkEditorKeydown("body", event));
        default:
            return false;
    }
}

const loadError = ref("");
const showDeleteModal = ref(false);
const deleting = ref(false);

// Root notes (no parent_id) — shown in the sidebar
const rootNotes = computed(() =>
    notes.value.filter((n) => n.parent_id == null),
);

// ── Sidebar search + parent picker (extracted composables) ──
const searchStore = useNoteSearch({
    token: tokenRef,
    streamSearchNotes,
    typeOptions,
    rootNotes,
    searchInputEl,
    handleArrowShortcut: (event) => keyboard.handleArrowShortcut(event),
    handleEnterShortcut: (event) => keyboard.handleEnterShortcut(event),
});
const {
    searchQuery,
    searchStatusMessage,
    searchError,
    searching,
    highlightedIndex,
    searchKeyboardMode,
    searchSelectedTypes,
    activeSearchSectionKey,
    searchSectionGroups,
    searchResults,
    searchSelectableEntries,
    allSearchTypeValues,
    hasSidebarSearch,
    sidebarList,
    searchTypePickerVisible,
    searchFilterSummary,
    setSearchTypes,
    toggleSearchType,
    toggleSearchSection,
    exitSearchSelectionMode,
    focusSearchInput,
    clearSearchInput,
    onSearchInput,
    doSearch,
    onSearchFieldKeydown,
} = searchStore;

// Breadcrumb ancestors of the selected note (main view)
const ancestors = ref([]);

const parentStore = useParentSearch({
    token: tokenRef,
    streamSearchNotes,
    selected,
    notes,
    dirty,
    ancestors,
    handleArrowShortcut: (event) => keyboard.handleArrowShortcut(event),
    handleEnterShortcut: (event) => keyboard.handleEnterShortcut(event),
});
const {
    parentSearch,
    parentSearchStatusMessage,
    parentSearching,
    showParentPicker,
    parentSearchActive,
    parentKeyboardMode,
    parentHighlightedIndex,
    parentSectionGroups,
    parentOptions,
    parentSelectableEntries,
    populateParentSearch,
    resetParentSearch,
    onParentSearchInput,
    selectParent,
    clearParent,
    toggleParentSearchSection,
    onParentFieldKeydown,
} = parentStore;
const {
    closeLinkHintMode,
    closeLinkSearch,
    linkHintEntries,
    linkHintMode,
    linkHintTyped,
    linkKeyboardMode,
    linkPopupStyle,
    linkSearchIndex,
    linkSearchOwnsFocus,
    linkSearchQuery,
    linkSearchResults,
    linkSearchSectionGroups,
    linkSearchStatusMessage,
    linkSearchTarget,
    linkSearchVisible,
    linkSearching,
    linkSelectableEntries,
    onLinkEditorCaretMove,
    onLinkEditorInput,
    onLinkEditorKeydown,
    onLinkEditorScroll,
    scheduleLinkHintRefresh,
    selectLinkResult,
    toggleLinkHintMode,
    toggleLinkSearchSection,
} = useNoteLinkSearch({
    token: props.token,
    streamSearchNotes,
    targets: {
        body: createMonacoLinkTarget({
            componentRef: monacoBody,
            wrapperRef: bodyEditorWrapper,
            textRef: editBody,
        }),
        reply: createTextareaLinkTarget({
            elementRef: newReplyTextarea,
            textRef: newReplyBody,
        }),
        threadReply: createTextareaLinkTarget({
            elementRef: threadReplyTextarea,
            textRef: threadReplyBody,
        }),
    },
    mainChatFeedEl,
    threadChatFeedEl,
    hideHintOverlay: () => hideHintOverlay?.(),
    hintRefreshSources: [
        selectedRendererKey,
        threadRendererKey,
        () => selected.value?.id ?? 0,
        () => threadNote.value?.id ?? 0,
        isEditing,
        () =>
            children.value
                .map((child) => `${child.id}:${child.updated_at || child.created_at || ""}`)
                .join("|"),
        () =>
            threadChildren.value
                .map(
                    (child) =>
                        `${child.id}:${child.updated_at || child.created_at || ""}`,
                )
                .join("|"),
    ],
});

function onBeforeUnload(event) {
    if (!hasUnsavedSelectedChanges() && !hasUnsavedThreadChanges()) return;
    event.preventDefault();
    event.returnValue = "";
}

function openOptions() {
    if (!confirmLeaveCurrentNote()) return;
    emit("navigate-options");
}

// The app logo opens the singleton Mastodon client note: the existing note
// if there is one, otherwise a freshly created one. It always opens in the
// MAIN editor (not the thread sidebar) — the logo is a primary navigation
// target.
async function openMastodonNote() {
    if (!confirmLeaveCurrentNote()) return;
    let note = notes.value.find((n) => n.type === "mastodon");
    if (!note) {
        try {
            note = await createNote(
                props.token,
                "Mastodon",
                "",
                null,
                "mastodon",
                null,
                [],
            );
            await loadNotes();
        } catch {
            return;
        }
    }
    if (note) await selectNote(note, { skipDirtyCheck: true });
}

function focusNoteTitle() {
    editTitleInput.value?.focus();
}

function focusBodyEditor() {
    monacoBody.value?.focus();
}

function focusReplyTitle() {
    newReplyTitleInput.value?.focus();
}

function focusReplyBody() {
    newReplyTextarea.value?.focus();
}

function focusThreadReplyTitle() {
    threadReplyTitleInput.value?.focus();
}

function focusThreadReplyBody() {
    threadReplyTextarea.value?.focus();
}

function toggleHotkeysHelp() {
    const active = document.activeElement;
    if (isEditing.value && isEditableElement(active)) {
        return;
    }
    showHotkeys.value = !showHotkeys.value;
}

const shortcutDefinitions = computed(() =>
    createNotesViewShortcutDefinitions({
        state: {
            selected,
            threadNote,
            threadEditNoteID,
            threadDirty,
            threadSaving,
            isEditing,
            dirty,
            saving,
            canSendReply,
            canSendThreadReply,
            showDeleteModal,
            deleting,
            notes,
        },
        handlers: {
            toggleHotkeysHelp,
            toggleLinkHintMode,
            openOptions,
            newNote,
            focusSearchInput,
            focusNoteTitle,
            focusBodyEditor,
            toggleEdit,
            newChildNote,
            onAttachFile,
            save: (target) =>
                target === "thread" ? saveThreadEdit() : save(),
            toggleHistory,
            togglePin,
            confirmDelete,
            focusReplyTitle,
            focusReplyBody,
            sendReply,
            focusThreadReplyTitle,
            focusThreadReplyBody,
            closeThreadSidebar,
            selectNote,
            sendThreadReply,
            doDelete,
            handleArrowShortcut: (event) => handleArrowShortcut(event),
            handleEnterShortcut: (event) => handleEnterShortcut(event),
            handleEscapeShortcut: (event) => handleEscapeShortcut(event),
        },
        fetchNote,
        token: tokenRef,
        requestAnimationFrameFn: (fn) => requestAnimationFrame(fn),
        getSaveTarget: () => {
            const active = document.activeElement;
            if (active?.closest?.(".thread-inline-editor")) return "thread";
            if (active?.closest?.(".editor-pane")) return "main";
            if (
                active?.closest?.(".thread-sidebar") &&
                threadEditNoteID.value != null
            ) {
                return "thread";
            }
            return threadEditNoteID.value != null ? "thread" : "main";
        },
    }),
);

const {
    showHelp: showHotkeys,
    hintOverlayVisible: shortcutHintsVisible,
    helpItems: hotkeys,
    getHintLabel,
    getShortcutLabel,
    isShortcutEnabled,
    hideHintOverlay,
} = useKeyboardShortcuts(shortcutDefinitions, {
    suspendWhen: () => linkHintMode.value,
});

// Shared list-keyboard dispatch (sidebar search / parent picker / link search)
const keyboard = useSearchListKeyboard({
    linkHintMode,
    closeLinkHintMode,
    linkSearchVisible,
    closeLinkSearch,
    linkSearchOwnsFocus,
    linkKeyboardMode,
    linkSelectableEntries,
    linkSearchResults,
    linkSearchIndex,
    toggleLinkSearchSection,
    selectLinkResult,
    searchKeyboardMode,
    highlightedIndex,
    sidebarList,
    hasSidebarSearch,
    searchQuery,
    activeSearchSectionKey,
    activeSectionKeyForIndex: searchStore.activeSectionKeyForIndex,
    exitSearchSelectionMode,
    clearSearchInput,
    searchInputEl,
    toggleSearchSection,
    parentKeyboardMode,
    parentSelectableEntries,
    parentOptions,
    parentHighlightedIndex,
    showParentPicker,
    toggleParentSearchSection,
    selectParent,
    showHotkeys,
    showDeleteModal,
    showHistory,
    threadEditNoteID,
    cancelThreadEdit,
    threadNote,
    closeThreadSidebar,
    selectNote,
    selectSearchResult,
});
const {
    handleEscapeShortcut,
    handleArrowShortcut,
    handleEnterShortcut,
} = keyboard;

// Edit / View toggle
const renderedBody = computed(() =>
    renderEditorPreview(editBody.value, selected.value?.attachments),
);

async function togglePin(note) {
    if (!note?.id) return;
    const newPinned = !note.pinned;
    try {
        await setNotePin(props.token, note.id, newPinned);
        // Reload the note list so sort order (pinned first) is correct.
        await loadNotes();
        // Update selected note pinned state.
        if (selected.value?.id === note.id) {
            selected.value.pinned = newPinned;
        }
    } catch (e) {
        saveError.value = e.message;
    }
}

// --- highly private flag (remote LLM providers never read these notes) ---

async function toggleHighPrivate(note) {
    if (!note?.id) return;
    const newValue = !note.high_private;
    try {
        await setNotePrivacy(props.token, note.id, newValue);
        await loadNotes();
        if (selected.value?.id === note.id) {
            selected.value.high_private = newValue;
        }
    } catch (e) {
        saveError.value = e.message;
    }
}

// --- archive chat (RAG) ---

const showArchiveChat = ref(false);

function onChatSelectNote(id) {
    showArchiveChat.value = false;
    selectNoteById(id);
}

const {
    loadNotes: loadNotesData,
    loadAncestors,
    refreshSelectedCollections,
    refreshSelectedInPlace,
    refreshThreadNoteInPlace,
} = useNoteRefresh({
    token: tokenRef,
    notes,
    loading,
    loadError,
    ancestors,
    threadAncestors,
    selected,
    threadNote,
    threadEditActive,
    threadSaveError,
    noteType,
    children,
    childrenLoaded,
    threadChildrenLoaded,
    history,
    showHistory,
    activeUploads,
    fetchNotes,
    fetchNote,
    fetchAncestors,
    populateParentSearch,
    loadHistory,
    loadChildren,
    loadThreadChildren,
    applySelectedDetail,
    applyThreadDetail,
    closeThreadSidebar,
    pushURL: () => pushURL(),
});

// Kept as a hoisted delegate because earlier composables receive loadNotes
// during setup, before this refresh store is initialized.
async function loadNotes() {
    return loadNotesData();
}

const { editingElsewhere, threadEditingElsewhere, liveRefreshPending } =
    useNotesLiveSync({
        selected,
        threadNote,
        threadEditNoteID,
        threadEditBody,
        threadEditActive,
        threadDirty,
        threadSaving,
        isEditing,
        editBody,
        dirty,
        saving,
        hasSidebarSearch,
        activeUploads,
        sendLiveMessage,
        loadNotes,
        refreshSidebarSearch: doSearch,
        refreshSelectedCollections,
        refreshSelectedInPlace,
        refreshThreadNoteInPlace,
        applyInlineUploadResolution,
    });

watch([showHotkeys, showDeleteModal], ([hotkeysOpen, deleteOpen]) => {
    if (hotkeysOpen || deleteOpen) {
        closeLinkHintMode();
    }
});

onMounted(() => {
    loadNotes();
    fetchAndMergeManifests(props.token);
    // Resume any interrupted uploads from IndexedDB
    resumeStoredUploads(props.token);
});

async function selectNote(
    note,
    { skipDirtyCheck = false, updateURL = true } = {},
) {
    if (!skipDirtyCheck && !confirmLeaveCurrentNote()) {
        return false;
    }

    mobileSidebarOpen.value = false;
    closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
    // Re-fetch from server to get full enriched data (plugin.config, plugin.view, etc.)
    try {
        const full = await fetchNote(props.token, note.id);
        applySelectedDetail(full);
    } catch (e) {
        // Do NOT fall back to the sidebar summary: it carries no plugin
        // config, so a table/recipe note would render empty and a save
        // would overwrite the persisted plugin data with whatever the
        // user types into the empty editor. Keep the current selection
        // and surface the error instead.
        saveError.value = `Could not load note: ${e?.message || "network error"}`;
        return false;
    }
    dirty.value = false;
    saveError.value = "";
    clearHistory();
    isEditing.value = false;
    highlightedIndex.value = rootNotes.value.indexOf(note);
    const noteTypeVal = noteType.value || "standard";
    if (isLazyChildren(noteTypeVal)) {
        children.value = [];
        childrenLoaded.value = false;
    } else {
        loadChildren(note.id);
    }
    loadRelated(note.id);
    populateParentSearch(note);
    await loadAncestors(note.id);
    if (updateURL) {
        pushURL();
    }
    return true;
}

async function selectSearchResult(
    sr,
    {
        skipDirtyCheck = false,
        updateURL = true,
        preserveHighlight = false,
        highlightIndex = -1,
    } = {},
) {
    if (!skipDirtyCheck && !confirmLeaveCurrentNote()) {
        return false;
    }

    closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
    // Re-fetch full note for proper hydration.
    try {
        const full = await fetchNote(props.token, sr.id);
        applySelectedDetail(full);
    } catch (e) {
        // Same reasoning as selectNote: a config-less fallback detail
        // would render plugin notes empty and invite destructive saves.
        saveError.value = `Could not load note: ${e?.message || "network error"}`;
        return false;
    }
    dirty.value = false;
    saveError.value = "";
    clearHistory();
    isEditing.value = false;
    if (preserveHighlight && highlightIndex >= 0) {
        highlightedIndex.value = highlightIndex;
    } else {
        searchKeyboardMode.value = true;
        highlightedIndex.value = searchSelectableEntries.value.findIndex(
            (entry) => entry.kind === "result" && entry.item.result.id === sr.id,
        );
    }
    const noteTypeVal = noteType.value || "standard";
    if (isLazyChildren(noteTypeVal)) {
        children.value = [];
        childrenLoaded.value = false;
    } else {
        loadChildren(sr.id);
    }
    loadRelated(sr.id);
    populateParentSearch(selected.value);
    await loadAncestors(sr.id);
    if (updateURL) {
        pushURL();
    }
    return true;
}

function newNote(
    parentNote = null,
    { skipDirtyCheck = false, updateURL = true } = {},
) {
    if (!skipDirtyCheck && !confirmLeaveCurrentNote()) {
        return false;
    }

    closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
    // On mobile the user taps + New Note from the drawer; the fresh editor
    // must not stay hidden behind it (selectNote does the same).
    mobileSidebarOpen.value = false;
    const defaultType = parentNote
        ? getDefaultChildType(parentNote.type)
        : "standard";
    selected.value = {
        id: null,
        title: "",
        body: "",
        type: defaultType,
        parent_id: parentNote ? parentNote.id : null,
    };
    liveRefreshPending.value = false;
    selectedRendererKey.value += 1;
    editTitle.value = "";
    editBody.value = "";
    noteType.value = defaultType;
    const typeDef = getNoteTypeOrDefault(defaultType);
    customData.value = typeDef.emptyCustomData();
    resetTags();
    dirty.value = true;
    saveError.value = "";
    clearHistory();
    highlightedIndex.value = -1;
    children.value = [];
    childrenLoaded.value = false;
    resetParentSearch();
    ancestors.value = [];
    isEditing.value = true;
    if (parentNote) {
        parentSearch.value = parentNote.title || "";
    }
    if (updateURL) {
        pushURL();
    }
    requestAnimationFrame(() => monacoBody.value?.focus());
    return true;
}

function newChildNote() {
    if (!selected.value?.id) return;
    const created = newNote(selected.value);
    if (!created) return;
    isEditing.value = true;
    requestAnimationFrame(() => monacoBody.value?.focus());
}

function confirmDelete() {
    showDeleteModal.value = true;
}

async function doDelete() {
    if (!confirmLeaveThread()) return;
    deleting.value = true;
    saveError.value = "";
    try {
        await deleteNote(props.token, selected.value.id);
        notes.value = notes.value.filter((n) => n.id !== selected.value.id);
        selected.value = null;
        liveRefreshPending.value = false;
        closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
        showDeleteModal.value = false;
        pushURL();
    } catch (e) {
        saveError.value = e?.message || String(e);
    } finally {
        deleting.value = false;
    }
}

function selectBreadcrumb(anc) {
    if (anc.id === selected.value?.id) return;
    selectNote(anc);
}

// Child path: breadcrumb-based path for a child note
function selectNoteFromChild(child) {
    // On mobile / narrow screens, navigate into the note directly
    if (window.innerWidth < 768) {
        selectNote(child);
        return;
    }
    // Otherwise open the thread in the right sidebar
    openThreadSidebar(child);
}

// openNoteInThreadById is called from NoteTypeRenderer (e.g., recipe overview cards)
// when the user clicks a linked note. It opens the note in the thread sidebar.
async function selectNoteById(id) {
    // Try to find the note in our loaded list first.
    let note = notes.value.find((n) => n.id === id);
    if (!note) {
        // Fetch fresh from the server.
        try {
            note = await fetchNote(props.token, id);
            if (note && !notes.value.some((n) => n.id === note.id)) {
                notes.value.push(note);
            }
        } catch {
            return;
        }
    }
    if (!note) return;
    if (isMobile.value) {
        // No thread sidebar on mobile -> open the target note as the main view.
        await selectNote(note);
        return;
    }
    // Open in the thread sidebar (right panel) instead of replacing the main editor.
    openThreadSidebar(note);
}

async function importRecipes(importJSON) {
    if (!selected.value || typeof importJSON !== "string") {
        return;
    }

    saveError.value = "";
    saving.value = true;
    try {
        await ensureSelectedNoteSaved();
        const result = await pluginActionV2(
            props.token,
            selected.value.id,
            "import_recipes_json",
            { import_json: importJSON },
        );
        await loadNotes();
        const refreshed = await fetchNote(
            props.token,
            result?.primary_note_id || selected.value.id,
        );
        applySelectedDetail(refreshed);
        dirty.value = false;
        isEditing.value = false;
        populateParentSearch(refreshed);
        loadChildren(refreshed.id);
        await loadAncestors(refreshed.id);
        pushURL();
    } catch (e) {
        saveError.value = e.message;
    } finally {
        saving.value = false;
    }
}

onMounted(() => {
    window.addEventListener("click", onClickOutside);
    window.addEventListener("popstate", onPopstate);
    window.addEventListener("beforeunload", onBeforeUnload);
    window.addEventListener("keydown", onThreadSidebarCtrlKeyDown, true);
    window.addEventListener("keyup", onThreadSidebarCtrlKeyUp, true);
    window.addEventListener("blur", onThreadSidebarCtrlBlur);
    // Restore state from URL on initial load
    loadFromURL();
});

onUnmounted(() => {
    window.removeEventListener("click", onClickOutside);
    window.removeEventListener("popstate", onPopstate);
    window.removeEventListener("beforeunload", onBeforeUnload);
    window.removeEventListener("keydown", onThreadSidebarCtrlKeyDown, true);
    window.removeEventListener("keyup", onThreadSidebarCtrlKeyUp, true);
    window.removeEventListener("blur", onThreadSidebarCtrlBlur);
    searchStore.dispose();
    parentStore.dispose();
});

function onClickOutside(e) {
    if (linkHintMode.value) {
        closeLinkHintMode();
    }
    if (!e.target.closest(".parent-picker-wrapper")) {
        showParentPicker.value = false;
    }
}

// URL routing: /note/<id:slug>[/thread/<id:slug>] ↔ note + thread selection
const { pushURL, loadFromURL, onPopstate } = useNoteUrlSync({
    token: tokenRef,
    notes,
    selected,
    threadNote,
    ancestors,
    threadAncestors,
    isMobile,
    fetchNote,
    selectNote,
    newNote,
    openThreadSidebar,
    closeThreadSidebar,
    confirmLeaveCurrentNote,
    closeLinkHintMode,
});
</script>
<style scoped src="./styles/notesview/layout.css"></style>
<style scoped src="./styles/notesview/sidebar.css"></style>
<style scoped src="./styles/notesview/editor.css"></style>
<style scoped src="./styles/notesview/note-body.css"></style>
<style scoped src="./styles/notesview/panels.css"></style>
<style scoped src="./styles/notesview/mobile.css"></style>
<style scoped src="./styles/notesview/chat-composer.css"></style>
<style scoped src="./styles/notesview/theme-overrides.css"></style>
