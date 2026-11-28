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
        <aside class="sidebar">
            <div class="sidebar-header">
                <div class="shortcut-anchor sidebar-logo-anchor">
                    <img
                        src="../assets/MentisEterna_logo.svg"
                        alt="Logo"
                        class="app-logo"
                        :title="getShortcutLabel('show-shortcuts')"
                        @click="showHotkeys = !showHotkeys"
                    />
                    <ShortcutHint
                        v-if="shortcutHintsVisible"
                        :label="getHintLabel('show-shortcuts')"
                    />
                </div>
                <span
                    class="app-title"
                    title="Device Teleport"
                    @click="openTeleportModal"
                    >MentisEterna</span
                >
                <span class="ws-indicator" :class="{ connected: wsConnected, disconnected: !wsConnected }" :title="wsIndicatorTitle">
                    <span class="ws-dot"></span>
                    <span v-if="wsLatency != null" class="ws-latency">{{ wsLatency }} ms</span>
                </span>
                <button
                    class="btn-ghost icon-btn shortcut-anchor"
                    title="Archive chat — ask questions over your notes (RAG)"
                    @click="showArchiveChat = true"
                >
                    ⚡
                </button>
                <button
                    class="btn-ghost icon-btn shortcut-anchor"
                    :title="getShortcutLabel('open-options')"
                    @click="openOptions"
                >
                    ⚙
                    <ShortcutHint
                        v-if="shortcutHintsVisible"
                        :label="getHintLabel('open-options')"
                    />
                </button>
                <button
                    v-if="isMobile && selected"
                    type="button"
                    class="btn-ghost icon-btn sidebar-close-btn"
                    aria-label="Close sidebar"
                    title="Close sidebar"
                    @click="closeMobileSidebar"
                >
                    ✕
                </button>
            </div>
            <button
                class="btn-amber new-btn shortcut-anchor"
                :title="getShortcutLabel('new-note')"
                @click="newNote"
            >
                + New Note
                <ShortcutHint
                    v-if="shortcutHintsVisible"
                    :label="getHintLabel('new-note')"
                />
            </button>
            <div class="search-box shortcut-anchor">
                <div class="search-input-row">
                    <input
                        v-model="searchQuery"
                        ref="searchInputEl"
                        type="text"
                        placeholder="Search notes… (.i filters, .a all, .t tags)"
                        class="search-input"
                        :title="getShortcutLabel('focus-search')"
                        @input="onSearchInput"
                        @focus="closeLinkSearch()"
                        @keydown="onSearchFieldKeydown"
                    />
                    <button
                        v-if="searchQuery.trim()"
                        type="button"
                        class="search-clear-btn"
                        :class="{ spinning: searching }"
                        title="Clear search"
                        aria-label="Clear search"
                        @click="clearSearchInput({ focus: true })"
                    >
                        ✕
                    </button>
                </div>
                <div class="search-box-meta">
                    <div v-if="searchFilterSummary" class="search-filter-summary">
                        {{ searchFilterSummary }}
                    </div>
                    <div v-if="searchStatusMessage" class="search-stream-status">
                        {{ searchStatusMessage }}
                    </div>
                </div>
                <div v-if="searchTypePickerVisible" class="search-type-panel">
                    <div class="search-type-panel-header">
                        <span class="search-type-panel-title"
                            >Include note types</span
                        >
                        <div class="search-type-panel-actions">
                            <button
                                type="button"
                                class="btn-ghost btn-sm search-type-action"
                                @click="setSearchTypes(['standard'])"
                            >
                                Standard
                            </button>
                            <button
                                type="button"
                                class="btn-ghost btn-sm search-type-action"
                                @click="setSearchTypes(allSearchTypeValues)"
                            >
                                All
                            </button>
                        </div>
                    </div>
                    <label
                        v-for="opt in typeOptions"
                        :key="opt.value"
                        class="search-type-option"
                    >
                        <input
                            type="checkbox"
                            :checked="searchSelectedTypes.includes(opt.value)"
                            @change="
                                toggleSearchType(
                                    opt.value,
                                    $event.target.checked,
                                )
                            "
                        />
                        <span>{{ opt.label }}</span>
                    </label>
                </div>
                <ShortcutHint
                    v-if="shortcutHintsVisible"
                    :label="getHintLabel('focus-search')"
                    position="top-left"
                />
            </div>
            <div class="note-list shortcut-anchor">
                <ShortcutHint
                    v-if="shortcutHintsVisible"
                    label="↑↓"
                    position="top-left"
                />
                <ShortcutHint
                    v-if="shortcutHintsVisible"
                    label="↵"
                    position="top-right"
                />
                <div class="note-list-scroll">
                <!-- Search results mode -->
                <template v-if="hasSidebarSearch">
                    <div
                        v-for="(section, sectionIdx) in searchSectionGroups"
                        :key="section.key"
                        class="search-section"
                        :class="{
                            collapsed: section.collapsed,
                            highlighted:
                                searchKeyboardMode &&
                                highlightedIndex >= 0 &&
                                searchSelectableEntries[highlightedIndex]?.kind ===
                                    'section' &&
                                searchSelectableEntries[highlightedIndex]?.key ===
                                    section.key,
                        }"
                    >
                        <button
                            type="button"
                            class="search-section-header"
                            :class="{
                                collapsed: section.collapsed,
                                highlighted:
                                    searchKeyboardMode &&
                                    highlightedIndex >= 0 &&
                                    searchSelectableEntries[highlightedIndex]?.kind ===
                                        'section' &&
                                    searchSelectableEntries[highlightedIndex]?.key ===
                                        section.key,
                            }"
                            @click="toggleSearchSection(section.key)"
                        >
                            <span class="search-section-heading">
                                <span class="search-section-caret">{{
                                    section.collapsed ? '▸' : '▾'
                                }}</span>
                                <span class="search-section-title">{{ section.label }}</span>
                            </span>
                            <span class="search-section-count">{{
                                section.items.length
                            }}</span>
                        </button>
                        <div
                            v-if="section.description && !section.collapsed"
                            class="search-section-description"
                        >
                            {{ section.description }}
                        </div>
                        <div
                            v-if="!section.collapsed"
                            v-for="(item, itemIdx) in section.items"
                            :key="item.key"
                            class="note-item search-note-item"
                            :class="{
                                active: selected?.id === item.result.id,
                                highlighted:
                                    searchKeyboardMode &&
                                    highlightedIndex >= 0 &&
                                    searchSelectableEntries[highlightedIndex]?.kind ===
                                        'result' &&
                                    searchSelectableEntries[highlightedIndex]?.item?.key ===
                                        item.key,
                            }"
                            @click="selectSearchResult(item.result)"
                        >
                            <span class="note-title-row">
                                <span class="note-title">{{
                                    item.result.title || "Untitled"
                                }}</span>
                                <span
                                    v-if="
                                        item.result.type &&
                                        item.result.type !== 'standard'
                                    "
                                    class="search-result-type"
                                >
                                    {{ noteTypeLabel(item.result.type) }}
                                </span>
                            </span>
                            <span
                                v-if="item.result.path"
                                class="search-result-path"
                                >{{ item.result.path }}</span
                            >
                            <span
                                v-if="item.result.tags && item.result.tags.length"
                                class="search-result-tags"
                                >{{ formatSearchTags(item.result.tags) }}</span
                            >
                            <span class="note-date"
                                >{{ fmtDate(item.result.updated_at) }} —
                                {{ relevancePct(item.result.distance) }}</span
                            >
                        </div>
                    </div>
                    <div v-if="searchError && !searching" class="empty-list">
                        {{ searchError }}
                    </div>
                    <div
                        v-else-if="searchResults.length === 0 && searching"
                        class="empty-list"
                    >
                        {{ searchStatusMessage || "Searching…" }}
                    </div>
                    <div
                        v-else-if="searchResults.length === 0 && !searching"
                        class="empty-list"
                    >
                        No results
                    </div>
                </template>
                <!-- Standard list mode (root notes only) -->
                <template v-else>
                    <div
                        v-for="(note, idx) in rootNotes"
                        :key="note.id"
                        class="note-item"
                        :class="{
                            active: selected?.id === note.id,
                            highlighted: highlightedIndex === idx,
                        }"
                        @click="selectNote(note)"
                    >
                        <span class="note-title">{{
                            note.title || "Untitled"
                        }}</span>
                        <span class="note-date">{{
                            fmtDate(note.updated_at)
                        }}</span>
                        <span
                            v-if="note.pinned"
                            class="pin-indicator"
                            title="Pinned"
                        >
                            📌
                        </span>
                        <span
                            v-if="note.high_private"
                            class="pin-indicator private-lock"
                            title="Highly private — remote LLMs never read this"
                        >
                            🔒
                        </span>
                    </div>
                    <div
                        v-if="rootNotes.length === 0 && !loading"
                        class="empty-list"
                    >
                        No notes yet
                    </div>
                </template>
                <div v-if="loading && !hasSidebarSearch" class="empty-list">
                    Loading…
                </div>
                <div v-if="loadError" class="empty-list load-error">
                    {{ loadError }}
                </div>
                </div>
            </div>
        </aside>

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
                                        <div
                                            v-if="!section.collapsed"
                                            v-for="item in section.items"
                                            :key="item.key"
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
                            @keydown="onLinkEditorKeydown('reply', $event)"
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
            :send-reply="sendThreadReply"
            :load-children="loadThreadChildren"
            :select-child="selectThreadChild"
            :open-breadcrumb="openThreadSidebar"
            :close="closeThreadSidebar"
            :open-in-main="selectNote"
            :open-note-by-id="selectNoteById"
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
    sendLiveMessage,
} from "../api.js";
import NoteTypeRenderer from "../components/NoteTypeRenderer.vue";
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
import {
    isEditableElement,
    useKeyboardShortcuts,
} from "../composables/useKeyboardShortcuts.js";
import {
    formatSearchTags,
    noteTypeLabel,
    relevancePct,
} from "./notesViewSearch.js";
import { useNoteEditor } from "../composables/useNoteEditor.js";
import { fmtDate, fmtDateFull } from "../format.js";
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
    confirmLeaveCurrentNote,
    ensureSelectedNoteSaved,
    save,
    saveReplacedPlaceholder,
} = editor;
const editTitleInput = ref(null);
const searchInputEl = ref(null);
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
const { enqueueAttachment, enqueueInline, enqueueMultipleInline, resumeStoredUploads, active: activeUploads } = useUploadQueue();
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
    applyThreadDetail,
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
    loadNotes,
    children,
    saveError,
    selectNote,
    linkHintActive: () => linkHintMode.value,
    hideHints: () => hideHintOverlay?.(),
    pushURL: () => pushURL(),
});

// File attachments: attach modal, drag-drop/paste inline uploads, removal
const {
    onAttachFile,
    onChunkedUploadComplete,
    onBodyDrop,
    onBodyPaste,
    addAttachmentIfNew,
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
    searchSections,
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
    selectableEntryKeyForIndex,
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
    collapseActiveLinkSection,
    expandActiveLinkSection,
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
    if (!hasUnsavedSelectedChanges()) return;
    event.preventDefault();
    event.returnValue = "";
}

function openOptions() {
    if (!confirmLeaveCurrentNote()) return;
    emit("navigate-options");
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

const shortcutDefinitions = computed(() => [
    {
        id: "show-shortcuts",
        description: "Toggle keyboard shortcuts help",
        hintKey: "K",
        keys: ["Shift+?"],
        allowInInput: true,
        handler: () => toggleHotkeysHelp(),
    },
    {
        id: "show-link-hints",
        description: "Show link hints for visible note links",
        keys: ["Ctrl+L"],
        allowInInput: true,
        enabled: () => Boolean(selected.value || threadNote.value),
        handler: () => toggleLinkHintMode(),
    },
    {
        id: "open-options",
        description: "Open options",
        hintKey: "O",
        keys: ["Mod+,"],
        allowInInput: true,
        handler: () => openOptions(),
    },
    {
        id: "new-note",
        description: "Create a new note",
        hintKey: "N",
        keys: ["Mod+N"],
        allowInInput: true,
        handler: () => newNote(),
    },
    {
        id: "focus-search",
        description: "Focus the search bar",
        hintKey: "/",
        keys: ["Mod+K", "Ctrl+/"],
        allowInInput: true,
        handler: () => focusSearchInput(),
    },
    {
        id: "focus-note-title",
        description: "Focus the note title",
        hintKey: "Q",
        enabled: () => Boolean(selected.value) && isEditing.value,
        handler: () => focusNoteTitle(),
    },
    {
        id: "focus-note-body",
        description: "Focus the note body",
        hintKey: "W",
        enabled: () => Boolean(selected.value) && isEditing.value,
        handler: () => focusBodyEditor(),
    },
    {
        id: "toggle-edit",
        description: "Toggle edit / preview",
        hintKey: "E",
        keys: ["Mod+E"],
        allowInInput: true,
        enabled: () => Boolean(selected.value),
        handler: () => {
            if (!selected.value) return;
            toggleEdit();
            if (isEditing.value) {
                requestAnimationFrame(() => focusBodyEditor());
            }
        },
    },
    {
        id: "new-child-note",
        description: "Create a child note",
        hintKey: "J",
        allowInInput: true,
        enabled: () => Boolean(selected.value?.id),
        handler: () => newChildNote(),
    },
    {
        id: "attach-file",
        description: "Attach a file",
        hintKey: "A",
        allowInInput: true,
        enabled: () => Boolean(selected.value?.id),
        handler: () => onAttachFile(),
    },
    {
        id: "save-note",
        description: "Save the current note",
        hintKey: "S",
        keys: ["Mod+S"],
        allowInInput: true,
        enabled: () => Boolean(selected.value) && dirty.value && !saving.value,
        handler: () => {
            if (dirty.value && selected.value) save();
        },
    },
    {
        id: "toggle-history",
        description: "Toggle note history",
        hintKey: "H",
        keys: ["Mod+H"],
        allowInInput: true,
        enabled: () => Boolean(selected.value?.id),
        handler: () => toggleHistory(),
    },
    {
        id: "toggle-pin",
        description: "Pin or unpin the current note",
        hintKey: "P",
        allowInInput: true,
        enabled: () => Boolean(selected.value?.id),
        handler: () => togglePin(selected.value),
    },
    {
        id: "delete-note",
        description: "Delete the current note",
        hintKey: "D",
        allowInInput: true,
        enabled: () => Boolean(selected.value?.id),
        handler: () => confirmDelete(),
    },
    {
        id: "focus-reply-title",
        description: "Focus the reply title",
        hintKey: "I",
        allowInInput: true,
        enabled: () => Boolean(selected.value),
        handler: () => focusReplyTitle(),
    },
    {
        id: "focus-reply-body",
        description: "Focus the reply body",
        hintKey: "B",
        allowInInput: true,
        enabled: () => Boolean(selected.value),
        handler: () => focusReplyBody(),
    },
    {
        id: "send-reply",
        description: "Send the reply composer",
        hintKey: "R",
        keys: ["Mod+R"],
        allowInInput: true,
        enabled: () => canSendReply.value,
        handler: () => sendReply(),
    },
    {
        id: "focus-thread-reply-title",
        description: "Focus the thread reply title",
        hintKey: "G",
        enabled: () => Boolean(threadNote.value),
        handler: () => focusThreadReplyTitle(),
    },
    {
        id: "focus-thread-reply-body",
        description: "Focus the thread reply body",
        hintKey: "V",
        enabled: () => Boolean(threadNote.value),
        handler: () => focusThreadReplyBody(),
    },
    {
        id: "close-thread",
        description: "Close the thread sidebar",
        hintKey: "X",
        allowInInput: true,
        enabled: () => Boolean(threadNote.value),
        handler: () => closeThreadSidebar(),
    },
    {
        id: "open-thread-main-view",
        description: "Open the thread note in the main view",
        hintKey: "U",
        allowInInput: true,
        enabled: () => Boolean(threadNote.value),
        handler: () => {
            if (threadNote.value) selectNote(threadNote.value);
        },
    },
    {
        id: "send-thread-reply",
        description: "Send the thread reply composer",
        hintKey: "T",
        allowInInput: true,
        enabled: () => canSendThreadReply.value,
        handler: () => sendThreadReply(),
    },
    {
        id: "open-parent",
        description: "Open parent note in main view",
        keys: ["u"],
        enabled: () => Boolean(selected.value?.parent_id),
        handler: async () => {
            const parentId = selected.value?.parent_id;
            if (!parentId) return;
            let parent = notes.value.find((n) => n.id === parentId);
            if (!parent) {
                try {
                    parent = await fetchNote(props.token, parentId);
                } catch {
                    return;
                }
            }
            if (parent) selectNote(parent);
        },
    },
    {
        id: "cancel-delete",
        description: "Cancel delete",
        hintKey: "N",
        keys: ["Escape"],
        visible: () => showDeleteModal.value,
        enabled: () => !deleting.value,
        handler: () => {
            showDeleteModal.value = false;
        },
    },
    {
        id: "confirm-delete",
        description: "Confirm delete",
        hintKey: "Y",
        keys: ["Enter"],
        visible: () => showDeleteModal.value,
        enabled: () => !deleting.value,
        handler: () => doDelete(),
    },
    {
        id: "sidebar-up",
        description: "Move sidebar selection up",
        keys: ["ArrowUp"],
        allowInInput: true,
        handler: (event) => handleArrowShortcut(event),
    },
    {
        id: "sidebar-down",
        description: "Move sidebar selection down",
        keys: ["ArrowDown"],
        allowInInput: true,
        handler: (event) => handleArrowShortcut(event),
    },
    {
        id: "sidebar-open",
        description: "Open the highlighted note or link result",
        keys: ["Enter"],
        allowInInput: true,
        handler: (event) => handleEnterShortcut(event),
    },
    {
        id: "close-context",
        description: "Close the active panel or clear focus",
        keys: ["Escape"],
        allowInInput: true,
        handler: (event) => handleEscapeShortcut(event),
    },
]);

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

async function refreshSelectedCollections(noteId, typeValue = null) {
    if (!noteId) return;
    populateParentSearch(selected.value);
    await loadAncestors(noteId);
    if (showHistory.value) {
        await loadHistory(noteId);
    }
    const effectiveType = typeValue || selected.value?.type || noteType.value;
    if (childrenLoaded.value || !isLazyChildren(effectiveType || "standard")) {
        await loadChildren(noteId);
    }
}

async function refreshSelectedInPlace(noteId = selected.value?.id) {
    if (!noteId) return;
    // If uploads are in progress, skip the refresh to avoid replacing
    // the attachments array that active uploads are pushing to.
    if (activeUploads.value && activeUploads.value.length > 0) return;
    try {
        const full = await fetchNote(props.token, noteId);
        if (selected.value?.id !== noteId) return;
        applySelectedDetail(full);
        await refreshSelectedCollections(noteId, full.type);
    } catch (e) {
        if (selected.value?.id !== noteId) return;
        if ((e?.message || "").includes("not found")) {
            selected.value = null;
            children.value = [];
            ancestors.value = [];
            history.value = [];
            showHistory.value = false;
            pushURL();
        }
    }
}

async function refreshThreadNoteInPlace(noteId = threadNote.value?.id) {
    if (!noteId) return;
    try {
        const full = await fetchNote(props.token, noteId);
        if (threadNote.value?.id !== noteId) return;
        applyThreadDetail(full);
        if (
            threadChildrenLoaded.value ||
            !isLazyChildren((full.type || "standard") ?? "standard")
        ) {
            await loadThreadChildren();
        }
        try {
            threadAncestors.value = await fetchAncestors(props.token, noteId);
        } catch {
            threadAncestors.value = [];
        }
    } catch (e) {
        if (threadNote.value?.id !== noteId) return;
        if ((e?.message || "").includes("not found")) {
            closeThreadSidebar({ updateURL: false });
        }
    }
}

const { editingElsewhere, liveRefreshPending, scheduleLiveRefresh } =
    useNotesLiveSync({
        selected,
        threadNote,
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

async function loadNotes() {
    loading.value = true;
    loadError.value = "";
    try {
        notes.value = await fetchNotes(props.token);
    } catch (e) {
        loadError.value = e?.message || String(e);
    } finally {
        loading.value = false;
    }
}

async function selectNote(
    note,
    { skipDirtyCheck = false, updateURL = true } = {},
) {
    if (!skipDirtyCheck && !confirmLeaveCurrentNote()) {
        return false;
    }

    mobileSidebarOpen.value = false;
    threadNote.value = null;
    // Re-fetch from server to get full enriched data (plugin.config, plugin.view, etc.)
    try {
        const full = await fetchNote(props.token, note.id);
        applySelectedDetail(full);
    } catch {
        // Fallback to the sidebar data if fetch fails.
        applySelectedDetail(note);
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

    threadNote.value = null;
    // Re-fetch full note for proper hydration.
    try {
        const full = await fetchNote(props.token, sr.id);
        applySelectedDetail(full);
    } catch {
        applySelectedDetail({
            id: sr.id,
            title: sr.title,
            parent_id: sr.parent_id,
            type: sr.type || "standard",
            pinned: sr.pinned || false,
            high_private: sr.high_private || false,
            body: sr.body,
            created_at: sr.created_at,
            updated_at: sr.updated_at,
            tags: sr.tags || [],
        });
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

    threadNote.value = null;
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
    deleting.value = true;
    saveError.value = "";
    try {
        await deleteNote(props.token, selected.value.id);
        notes.value = notes.value.filter((n) => n.id !== selected.value.id);
        selected.value = null;
        liveRefreshPending.value = false;
        threadNote.value = null;
        showDeleteModal.value = false;
        pushURL();
    } catch (e) {
        saveError.value = e?.message || String(e);
    } finally {
        deleting.value = false;
    }
}

async function loadAncestors(noteId) {
    if (!noteId) {
        ancestors.value = [];
        return;
    }
    try {
        ancestors.value = await fetchAncestors(props.token, noteId);
    } catch {
        ancestors.value = [];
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
const { pushURL, replaceURL, loadFromURL, onPopstate } = useNoteUrlSync({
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
<style scoped>
.shortcut-anchor {
    position: relative;
}

.sidebar-logo-anchor {
    display: flex;
    align-items: center;
    justify-content: center;
}

.layout {
    display: flex;
    height: 100vh;
    overflow: hidden;
}

/* Sidebar */
.sidebar {
    width: 18em;
    min-width: min(18em, 100%);
    flex-shrink: 0;
    background: var(--panel-bg);
    border-right: 1px solid var(--border-color);
    display: flex;
    flex-direction: column;
    overflow: hidden;
}

.sidebar-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 1rem 1rem 0.75rem;
    border-bottom: 1px solid var(--border-color);
}

.app-logo {
    width: 3rem;
    height: 3rem;
    border-radius: 25%;
    cursor: pointer;
    transition: opacity 0.15s;
}
.app-logo:hover {
    opacity: 0.8;
}

.app-title {
    font-size: 1rem;
    font-weight: 700;
    color: var(--header-title-color);
    letter-spacing: 0.02em;
    cursor: pointer;
}

.app-title:hover {
    opacity: 0.8;
}

.ws-indicator {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    font-size: 0.75rem;
    color: var(--font-color-secondary);
}

.ws-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    display: inline-block;
    flex-shrink: 0;
    transition: background 0.3s;
}

.ws-indicator.connected .ws-dot {
    background: #22c55e;
    box-shadow: 0 0 4px #22c55e;
}

.ws-indicator.disconnected .ws-dot {
    background: #ef4444;
    box-shadow: 0 0 4px #ef4444;
}

.ws-latency {
    font-variant-numeric: tabular-nums;
}

.icon-btn {
    padding: 0.3rem 0.5rem;
    font-size: 1rem;
    line-height: 1;
}

.search-box {
    display: flex;
    flex-direction: column;
    gap: 0.55rem;
    padding: 0.75rem;
    border-bottom: 1px solid var(--border-color);
    background: linear-gradient(
        180deg,
        rgba(63, 224, 207, 0.08),
        rgba(63, 224, 207, 0)
    );
}

.search-input-row {
    position: relative;
    display: flex;
    align-items: center;
    width: 100%;
}

.search-input {
    width: 100%;
    font-size: 0.84rem;
    padding: 0.5rem 2.2rem 0.5rem 0.7rem;
    border-radius: 3px;
    border: 1px solid var(--border-color);
    background: var(--raised-bg);
}

.search-clear-btn {
    position: absolute;
    right: 0.45rem;
    top: 50%;
    transform: translateY(-50%);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.55rem;
    height: 1.55rem;
    border-radius: 2px;
    border: none;
    background: transparent;
    color: var(--font-color-secondary);
    cursor: pointer;
    flex-shrink: 0;
    transition:
        color 0.12s,
        background 0.12s;
}

.search-clear-btn:hover {
    color: var(--heading-color);
    background: color-mix(in srgb, var(--accent-teal) 10%, var(--raised-bg));
}

.search-clear-btn.spinning {
    animation: searchClearSpin 1s linear infinite;
}

.search-box-meta {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
}

.search-filter-summary {
    font-size: 0.72rem;
    color: var(--date-color);
    line-height: 1.35;
}

.search-stream-status {
    font-size: 0.72rem;
    line-height: 1.4;
    color: var(--accent-teal);
}

.search-type-panel {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    width: 100%;
    padding: 0.55rem 0.6rem;
    border: 1px solid var(--border-color);
    border-radius: 3px;
    background: var(--raised-bg);
}

.search-type-panel-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
}

.search-type-panel-title {
    font-size: 0.75rem;
    font-weight: 600;
    color: var(--font-color);
}

.search-type-panel-actions {
    display: flex;
    gap: 0.3rem;
}

.search-type-action {
    padding: 0.15rem 0.45rem;
}

.search-type-option {
    display: flex;
    align-items: center;
    gap: 0.45rem;
    font-size: 0.78rem;
    color: var(--font-color);
}

@keyframes searchClearSpin {
    from {
        transform: translateY(-50%) rotate(0deg);
    }
    to {
        transform: translateY(-50%) rotate(360deg);
    }
}

.new-btn {
    margin: 0.75rem;
    width: calc(100% - 1.5rem);
}

.note-list {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-height: 0;
}

.note-list-scroll {
    flex: 1;
    overflow-y: auto;
    padding: 0.25rem 0;
}

.note-list-scroll > .note-item:first-child {
    margin-top: 0.35rem;
}

.note-item {
    padding: 0.65rem 1rem;
    cursor: pointer;
    border-left: 3px solid transparent;
    transition:
        background 0.1s,
        border-color 0.1s;
    display: flex;
    flex-direction: column;
    gap: 0.2rem;
}

.note-item:hover {
    background: var(--raised-bg);
}

.note-item.active {
    background: var(--raised-bg);
    border-left-color: var(--accent-teal);
}

.note-item.highlighted {
    background: var(--raised-bg);
    border-left-color: var(--tag-bg-color);
}

.note-title-row {
    display: flex;
    align-items: center;
    gap: 0.45rem;
}

.note-title {
    font-size: 0.9rem;
    color: var(--font-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
    flex: 1;
}

.search-result-type {
    flex-shrink: 0;
    font-size: 0.63rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: color-mix(in srgb, var(--accent-teal) 82%, white 18%);
    background: color-mix(in srgb, var(--accent-teal) 18%, transparent);
    border: 1px solid color-mix(in srgb, var(--accent-teal) 38%, transparent);
    box-shadow: inset 0 0 0 1px rgba(255, 255, 255, 0.04);
    padding: 0.16rem 0.5rem;
    border-radius: 2px;
}

.search-result-path,
.search-result-tags {
    font-size: 0.72rem;
    color: var(--date-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.search-section + .search-section {
    margin-top: 0.55rem;
}

.search-section-header {
    width: calc(100% - 1rem);
    margin: 0 0.5rem;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.5rem 0.7rem;
    border: 1px solid color-mix(in srgb, var(--accent-teal) 26%, var(--border-color));
    border-radius: 4px;
    background: linear-gradient(
        180deg,
        color-mix(in srgb, var(--accent-teal) 18%, var(--raised-bg)),
        var(--raised-bg)
    );
    cursor: pointer;
    text-align: left;
    transition:
        border-color 0.12s,
        transform 0.12s,
        background 0.12s;
}

.search-section-header:hover {
    border-color: color-mix(in srgb, var(--accent-teal) 45%, var(--border-color));
    transform: translateY(-1px);
}

.search-section-header.collapsed {
    opacity: 0.92;
}

.search-section.highlighted .search-section-header,
.search-section-header.highlighted {
    border-color: color-mix(in srgb, var(--accent-teal) 55%, var(--border-color));
    box-shadow:
        inset 4px 0 0 var(--accent-teal),
        0 0 0 1px color-mix(in srgb, var(--accent-teal) 18%, transparent);
}

.search-section-heading {
    display: inline-flex;
    align-items: center;
    gap: 0.45rem;
    min-width: 0;
}

.search-section-caret {
    font-size: 0.85rem;
    color: var(--accent-teal);
    flex-shrink: 0;
}

.search-section-title {
    font-size: 0.7rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    text-transform: uppercase;
    color: color-mix(in srgb, var(--accent-teal) 70%, var(--font-color));
}

.search-section-count {
    font-size: 0.68rem;
    color: var(--accent-teal);
    font-variant-numeric: tabular-nums;
    border-radius: 2px;
    padding: 0.14rem 0.45rem;
    background: color-mix(in srgb, var(--accent-teal) 18%, transparent);
    border: 1px solid color-mix(in srgb, var(--accent-teal) 28%, transparent);
}

.search-section-description {
    padding: 0 1rem 0.35rem;
    font-size: 0.72rem;
    color: var(--date-color);
    line-height: 1.35;
}

.search-note-item {
    border-left-width: 4px;
}

.note-date {
    font-size: 0.75rem;
    color: var(--date-color);
}

.pin-indicator {
    position: absolute;
    right: 0.5rem;
    top: 50%;
    transform: translateY(-50%);
    font-size: 0.75rem;
    opacity: 0.5;
}

.note-item {
    position: relative;
}

.pin-editor-btn.pinned {
    color: var(--accent-amber);
}

.pin-indicator.private-lock {
    right: 2.1rem;
}

/* Highly private toggle in the editor toolbar */
.pin-editor-btn.high-private {
    color: var(--accent-amber);
    border-color: var(--accent-amber);
}

/* Related notes panel (semantic neighbors) */
.related-notes-panel {
    margin-top: 14px;
    padding-top: 12px;
    border-top: 1px solid var(--border-color);
    display: flex;
    flex-direction: column;
    gap: 8px;
}

.related-notes-label {
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0.08em;
    color: var(--font-color-secondary);
}

.related-notes-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
}

.related-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    background: var(--raised-bg, var(--panel-bg));
    border: 1px solid var(--border-color);
    border-radius: 2px;
    color: var(--font-color);
    font-family: var(--font-mono, monospace);
    font-size: 0.78rem;
    padding: 4px 9px;
    cursor: pointer;
    max-width: 260px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

.related-chip:hover {
    border-color: var(--accent-teal);
    color: var(--accent-teal);
}

.related-lock {
    font-size: 0.7rem;
    opacity: 0.9;
}

.empty-list {
    padding: 1.5rem 1rem;
    color: var(--font-color-secondary);
    font-size: 0.85rem;
    text-align: center;
}

.load-error {
    color: var(--heading-color);
    word-break: break-word;
}

/* Editor */
.editor-pane {
    /*flex: 1;*/
    display: block;
    /*flex-direction: column;*/
    overflow: auto;
    background: var(--html-bg);
    width: 100%;
}

.editor-header {
    display: grid;
    z-index: 100;
    grid-template-columns: auto minmax(0, 1fr) auto;
    /* Named grid areas let header blocks be repositioned freely. To move a
       block (e.g. the tag row), either change its `grid-area` below or
       reassign the area inside the grid-template-areas map. Columns are:
       left (mobile back button), middle (title + metadata), right (actions). */
    grid-template-areas:
        "back  bread actions"
        "title title title"
        "type type type"
        "tags tags tags"
        "tagsauto tagsauto tagsauto"
        "auto auto auto"
        "parent parent parent";
    align-items: start;
    min-height: 7.4em;
    gap: 0.75rem;
    padding: 0.85rem 1.25rem;
    border-bottom: 1px solid var(--border-color);
    background: var(--panel-bg);
    position: sticky;
    top: 0;
}

.mobile-back-btn {
    grid-area: back;
    display: none;
}

/* Title block — both the editing input and the read-only display map here. */
.title-input-anchor,
.title-display {
    grid-area: title;
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    min-width: 0;
}

.type-row {
    grid-area: type;
}
.tag-row {
    grid-area: tags;
}
.tag-row.auto-tags {
    grid-area: tagsauto;
}
.parent-row {
    grid-area: parent;
}
.breadcrumb-trail {
    grid-area: bread;
}

.title-input {
    flex: 1;
    font-size: 1.05rem;
    font-weight: 600;
    background: transparent;
    border: none;
    border-bottom: 1px solid transparent;
    border-radius: 0;
    padding: 0.2rem 0;
    width: 100%;
}

.title-input:focus {
    border-bottom-color: var(--accent-teal);
}

.title-display {
    flex: 1;
    font-size: 1.05rem;
    font-weight: 600;
    padding: 0.2rem 0;
    color: var(--font-color);
}

.editor-actions {
    grid-area: actions;
    display: flex;
    gap: 0.5rem;
    flex-shrink: 0;
    flex-wrap: wrap;
}

.edit-sync-banner {
    align-self: center;
    color: var(--header-title-color);
    font-size: 0.9rem;
    white-space: nowrap;
}

.btn-child {
    font-size: 0.82rem;
    padding: 0.45rem 0.85rem;
}

.save-error {
    padding: 0.4rem 1.25rem;
    font-size: 0.85rem;
    color: var(--heading-color);
    background: var(--panel-bg);
}

.save-info {
    padding: 0.4rem 1.25rem;
    font-size: 0.85rem;
    color: var(--tag-bg-color);
    background: var(--panel-bg);
}

/* Parent selector */
.type-row {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    margin-bottom: 0.25rem;
}

.type-select {
    background: var(--raised-bg);
    color: var(--font-color);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.35rem 0.5rem;
    font-size: 0.85rem;
    font-family: inherit;
    outline: none;
    cursor: pointer;
}

.type-select:focus {
    border-color: var(--accent-teal);
}

.tag-row {
    display: flex;
    align-items: flex-start;
    gap: 0.4rem;
    margin-bottom: 0.25rem;
    align-items: baseline;
}

.tag-list {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.3rem;
    flex: 1;
}

.tag-chip {
    display: inline-flex;
    align-items: center;
    gap: 0.2rem;
    background: var(--accent-teal);
    color: var(--html-bg);
    border-radius: 2px;
    padding: 0.15rem 0.55rem;
    font-size: 0.72rem;
    font-weight: 700;
    letter-spacing: 0.04em;
    text-transform: uppercase;
    white-space: nowrap;
}

.auto-tag-list {
    gap: 0.45rem;
}

.auto-tag-chip {
    background: var(--raised-bg);
    color: var(--font-color);
    border: 1px solid var(--border-color);
}

.auto-tag-refresh-btn {
    padding: 0.2rem 0.55rem;
    font-size: 0.75rem;
}

.tag-hint {
    font-size: 0.75rem;
    color: var(--font-color-secondary);
}

.auto-tag-hint {
    white-space: normal;
}

.auto-tag-error {
    padding: 0;
    background: transparent;
}

.tag-remove {
    background: none;
    border: none;
    color: var(--font-color-secondary);
    cursor: pointer;
    padding: 0;
    font-size: 0.85rem;
    line-height: 1;
    margin-left: 0.1rem;
}

.tag-remove:hover {
    color: var(--heading-color);
}

.tag-input-wrapper {
    position: relative;
    flex: 1;
    min-width: 100px;
}

.tag-input {
    width: 100%;
    border: 1px dashed var(--border-color);
    background: transparent;
    color: var(--font-color);
    padding: 0.2rem 0.4rem;
    border-radius: 4px;
    font-size: 0.75rem;
    outline: none;
    font-family: inherit;
}

.tag-input:focus {
    border-color: var(--accent-teal);
}

.tag-dropdown {
    position: absolute;
    top: 100%;
    left: 0;
    right: 0;
    margin-top: 2px;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    max-height: 160px;
    overflow-y: auto;
    z-index: 50;
    box-shadow: 0 4px 12px var(--shadow-color);
}

.tag-dropdown-item {
    padding: 0.35rem 0.6rem;
    font-size: 0.82rem;
    cursor: pointer;
    color: var(--font-color);
    transition: background 0.1s;
}

.tag-dropdown-item:hover {
    background: var(--panel-bg);
}

.parent-row {
    display: flex;
    align-items: center;
    gap: 0.4rem;
}

.parent-label {
    font-size: 0.75rem;
    color: var(--font-color-secondary);
    white-space: nowrap;
    flex-shrink: 0;
}

.parent-picker-wrapper {
    position: relative;
    flex: 1;
    max-width: 320px;
}

.parent-input {
    width: 100%;
    font-size: 0.8rem;
    padding: 0.25rem 0.5rem;
    border-radius: 4px;
}

.parent-clear-btn {
    position: absolute;
    right: 2px;
    top: 50%;
    transform: translateY(-50%);
    padding: 0.15rem 0.35rem;
    font-size: 0.7rem;
    border: none;
    background: transparent;
    color: var(--font-color-secondary);
}

.parent-clear-btn:hover {
    color: var(--heading-color);
}

.parent-dropdown {
    position: absolute;
    top: calc(100% + 6px);
    left: 0;
    right: 0;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 4px;
    max-height: 260px;
    overflow-y: auto;
    z-index: 50;
    box-shadow: 0 10px 30px rgba(0, 0, 0, 0.16);
}

.parent-dropdown-status,
.parent-dropdown-section-label {
    padding: 0.45rem 0.75rem;
    font-size: 0.7rem;
    color: var(--font-color-secondary);
    background: rgba(63, 224, 207, 0.04);
}

.parent-dropdown-status {
    color: var(--accent-teal);
}

.parent-dropdown-section-label {
    width: 100%;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    font-weight: 800;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    border: none;
    border-top: 1px solid var(--border-color);
    cursor: pointer;
    text-align: left;
}

.parent-dropdown-section-label:first-of-type {
    border-top: none;
}

.parent-dropdown-section-heading {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
}

.parent-dropdown-caret {
    color: var(--accent-teal);
}

.parent-dropdown-section-count {
    border-radius: 2px;
    padding: 0.12rem 0.4rem;
    color: var(--accent-teal);
    background: color-mix(in srgb, var(--accent-teal) 18%, transparent);
    border: 1px solid color-mix(in srgb, var(--accent-teal) 28%, transparent);
}

.parent-dropdown-item {
    display: flex;
    flex-direction: column;
    gap: 0.18rem;
    padding: 0.55rem 0.75rem;
    font-size: 0.82rem;
    cursor: pointer;
    color: var(--font-color);
    transition: background 0.1s;
}

.parent-dropdown-item:hover {
    background: var(--panel-bg);
}

.parent-dropdown-section-label.highlighted {
    color: color-mix(in srgb, var(--accent-teal) 78%, var(--font-color));
    box-shadow: inset 4px 0 0 var(--accent-teal);
}

.parent-dropdown-item.highlighted {
    background: color-mix(in srgb, var(--accent-teal) 12%, var(--panel-bg));
    box-shadow: inset 3px 0 0 var(--accent-teal);
}

.parent-dropdown-item.muted {
    color: var(--font-color-secondary);
    cursor: default;
}

.parent-dropdown-title-row {
    display: flex;
    align-items: center;
    gap: 0.4rem;
}

.parent-dropdown-title {
    flex: 1;
    min-width: 0;
    font-weight: 600;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.parent-dropdown-meta {
    font-size: 0.72rem;
    color: var(--date-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.breadcrumb-trail {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0;
    font-size: 0.78rem;
    margin-top: 0.3rem;
}

.editor-body {
    flex: 1;
    display: flex;
    overflow: hidden;
}

/* Monaco note body editor: raised, bordered surface that grows with content */
.body-monaco {
    flex: 1;
    min-width: 0;
}

.body-textarea-wrapper {
    position: relative;
    flex: 1;
    display: flex;
    overflow: visible;
}

/* Markdown rendered view */
.body-rendered {
    flex: 1;
    overflow-y: auto;
    padding: 1.25rem;
    line-height: 1.7;
    font-size: 0.95rem;
}

.history-panel {
    width: 280px;
    min-width: 220px;
    border-left: 1px solid var(--border-color);
    background: var(--panel-bg);
    display: flex;
    flex-direction: column;
    overflow: hidden;
}

.history-header {
    padding: 0.65rem 1rem;
    font-size: 0.8rem;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: var(--font-color-secondary);
    border-bottom: 1px solid var(--border-color);
}

.history-empty {
    padding: 1.25rem 1rem;
    font-size: 0.85rem;
    color: var(--font-color-secondary);
    text-align: center;
}

.history-entry {
    padding: 0.65rem 1rem;
    cursor: pointer;
    border-bottom: 1px solid var(--border-color);
    transition: background 0.1s;
    overflow-y: auto;
}

.history-entry:hover {
    background: var(--raised-bg);
}

.history-date {
    display: block;
    font-size: 0.75rem;
    color: var(--date-color);
    margin-bottom: 0.3rem;
}

.history-preview {
    font-size: 0.8rem;
    color: var(--font-color);
    white-space: pre-wrap;
    word-break: break-word;
    margin: 0;
    font-family: inherit;
    line-height: 1.5;
}

.btn-ghost.active {
    background: var(--raised-bg);
    border-color: var(--accent-teal);
    color: var(--accent-teal);
}

/* Children panel */
.children-panel {
    width: 260px;
    min-width: 200px;
    border-left: 1px solid var(--border-color);
    background: var(--panel-bg);
    display: flex;
    flex-direction: column;
    overflow: hidden;
}

.children-header {
    padding: 0.65rem 1rem;
    font-size: 0.8rem;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: var(--font-color-secondary);
    border-bottom: 1px solid var(--border-color);
}

.children-empty {
    padding: 1.25rem 1rem;
    font-size: 0.85rem;
    color: var(--font-color-secondary);
    text-align: center;
}

.child-item {
    padding: 0.65rem 1rem;
    cursor: pointer;
    border-bottom: 1px solid var(--border-color);
    transition: background 0.1s;
    display: flex;
    flex-direction: column;
    gap: 0.2rem;
}

.child-item:hover {
    background: var(--raised-bg);
}

.child-title {
    font-size: 0.85rem;
    color: var(--accent-teal);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.child-date {
    font-size: 0.7rem;
    color: var(--date-color);
}

.no-selection {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
    color: var(--font-color-secondary);
    font-size: 0.95rem;
}

/* Modal */
.modal-overlay {
    position: fixed;
    inset: 0;
    background: rgba(1, 16, 31, 0.75);
    display: flex;
    align-items: center;
    justify-content: center;
    z-index: 100;
}

.modal {
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 1.75rem 2rem;
    max-width: 360px;
    width: 90%;
}

.modal p {
    margin-bottom: 1.25rem;
    font-size: 0.95rem;
}

.modal-actions {
    display: flex;
    gap: 0.75rem;
    justify-content: flex-end;
}

@media (max-width: 767px) {
    .layout {
        height: 100vh;
        height: 100dvh;
    }
    /* No selection: the note list is the mobile landing screen (fullscreen). */
    .layout.mobile:not(.has-selection) .sidebar {
        position: fixed;
        inset: 0;
        width: 100%;
        min-width: 0;
        z-index: 40;
        border-right: none;
        transform: none;
        box-shadow: none;
    }
    /* With a note open: the sidebar is a left drawer, hidden by default and
       slid in by the ☰ menu button in the editor header. */
    .layout.mobile.has-selection .sidebar {
        position: fixed;
        top: 0;
        bottom: 0;
        left: 0;
        width: min(85vw, 320px);
        min-width: 0;
        z-index: 40;
        transform: translateX(-100%);
        transition: transform 0.28s ease;
        box-shadow: 2px 0 14px rgba(0, 0, 0, 0.25);
    }
    .layout.mobile.has-selection.sidebar-open .sidebar {
        transform: translateX(0);
    }

    /* Mobile header: still a grid, but with areas suited to a narrow column
       instead of the desktop 3-column map — back button + title on the first
       row, actions wrapping on their own row, then the metadata rows stacked.
       The grid-area names below are the same ones assigned per-block in the
       base styles, so they map in automatically; reposition by editing those. */
    .layout.mobile .editor-header {
        display: grid;
        grid-template-columns: 3rem auto auto;
        grid-template-areas:
            "back  bread bread"
            "title title title"
            "actions actions actions"
            "type type type"
            "tags tags tags"
            "tagsauto tagsauto tagsauto"
            "auto auto auto"
            "parent parent parent";
        align-items: start;
        gap: 0.5rem;
        padding: 0.7rem 0.85rem;
        min-height: 0;
        align-items: baseline;
        position: inherit;
    }
    .layout.mobile .editor-actions {
        flex-wrap: wrap;
    }
    /* With the pane scrolling, let the chat feed grow naturally and keep the
       composer pinned to the bottom. */
    .layout.mobile .chat-feed {
        flex: 0 0 auto;
        overflow: visible;
    }
    .layout.mobile .chat-composer {
        position: sticky;
        bottom: 0;
        z-index: 6;
        background: var(--panel-bg);
    }
    .mobile-back-btn,
    .layout.mobile .sidebar-close-btn {
        display: inline-flex;
        align-items: center;
        justify-content: center;
        width: 2.5rem;
        height: 2.5rem;
        padding: 0;
    }

    /* Tap-target sizing for phones */
    .note-item {
        min-height: 3rem;
    }
    .layout.mobile .btn {
        min-height: 2.5rem;
    }
}

/* History inline section */
.chat-history-section {
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    overflow: hidden;
}

.chat-history-section .history-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
}

/* =============================================
   Chat Composer (quick reply bar)
   ============================================= */

.chat-composer {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    padding: 0.7rem 1.25rem;
    border-top: 1px solid var(--border-color);
    background: var(--panel-bg);
}

/* ================================================
   HACKER TERMINAL DESIGN OVERRIDES
   Sharp corners, uppercase micro-labels, prompt glyph.
   ================================================ */

/* Sidebar header: uppercase wordmark + status micro-chip */
.sidebar-header {
    padding: 0.8rem 0.7rem 0.7rem;
    gap: 0.5rem;
}
.sidebar-header .app-logo {
    width: 2.4rem;
    height: 2.4rem;
}
.app-title {
    text-transform: uppercase;
    font-weight: 500;
    letter-spacing: 0.09em;
    font-size: 0.85rem;
    white-space: nowrap;
}
.ws-indicator {
    flex-shrink: 0;
    white-space: nowrap;
    gap: 0.25rem;
    font-size: 0.64rem;
    letter-spacing: 0.04em;
    border: 1px solid var(--border-color);
    border-radius: 2px;
    padding: 0.16rem 0.36rem;
    background: rgba(63, 224, 207, 0.04);
    color: var(--font-color-secondary);
}
.icon-btn {
    flex-shrink: 0;
}

/* Search: terminal prompt glyph, square field, cyan tint gradient */
.search-box {
    background: linear-gradient(
        180deg,
        rgba(63, 224, 207, 0.06),
        rgba(63, 224, 207, 0)
    );
}
.search-input-row::before {
    content: ">";
    position: absolute;
    left: 0.6rem;
    color: var(--accent-teal);
    font-weight: 700;
    pointer-events: none;
}
.search-input {
    border-radius: 3px;
    padding-left: 1.55rem;
    font-size: 0.8rem;
}

/* Sharp corners instead of soft pills/rounds */
.search-type-panel,
.search-section-header,
.note-item.active,
.note-item.highlighted {
    border-radius: 3px;
}
.search-result-type {
    border-radius: 2px;
}

/* Thinner active markers */
.note-item {
    border-left-width: 2px;
}
</style>
