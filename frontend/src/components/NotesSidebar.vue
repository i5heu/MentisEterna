<template>
        <aside class="sidebar">
            <div class="sidebar-header">
                <div class="shortcut-anchor sidebar-logo-anchor">
                    <img
                        src="../assets/MentisEterna_logo.svg"
                        alt="Logo"
                        class="app-logo"
                        title="Mastodon — open the Mastodon client note"
                        @click="openMastodonNote"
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
                        :ref="registerSearchInput"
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
                        v-for="section in searchSectionGroups"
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
                        <template v-for="item in section.items" :key="item.key">
                        <div
                            v-if="!section.collapsed"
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
                        </template>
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
</template>

<script setup>
import ShortcutHint from "./ShortcutHint.vue";
import { fmtDate } from "../format.js";
import {
    formatSearchTags,
    noteTypeLabel,
    relevancePct,
} from "../views/notesViewSearch.js";

const searchQuery = defineModel("searchQuery", {
    type: String,
    default: "",
});
const showArchiveChat = defineModel("showArchiveChat", {
    type: Boolean,
    default: false,
});

defineProps({
    selected: { type: Object, default: null },
    isMobile: { type: Boolean, default: false },
    wsConnected: { type: Boolean, default: false },
    wsIndicatorTitle: { type: String, default: "" },
    wsLatency: { type: Number, default: null },
    shortcutHintsVisible: { type: Boolean, default: false },
    getShortcutLabel: { type: Function, required: true },
    getHintLabel: { type: Function, required: true },
    openMastodonNote: { type: Function, required: true },
    openTeleportModal: { type: Function, required: true },
    openOptions: { type: Function, required: true },
    closeMobileSidebar: { type: Function, required: true },
    newNote: { type: Function, required: true },
    registerSearchInput: { type: Function, required: true },
    onSearchInput: { type: Function, required: true },
    closeLinkSearch: { type: Function, required: true },
    onSearchFieldKeydown: { type: Function, required: true },
    searching: { type: Boolean, default: false },
    clearSearchInput: { type: Function, required: true },
    searchFilterSummary: { type: String, default: "" },
    searchStatusMessage: { type: String, default: "" },
    searchTypePickerVisible: { type: Boolean, default: false },
    setSearchTypes: { type: Function, required: true },
    allSearchTypeValues: { type: Array, default: () => [] },
    typeOptions: { type: Array, default: () => [] },
    searchSelectedTypes: { type: Array, default: () => [] },
    toggleSearchType: { type: Function, required: true },
    hasSidebarSearch: { type: Boolean, default: false },
    searchSectionGroups: { type: Array, default: () => [] },
    searchKeyboardMode: { type: Boolean, default: false },
    highlightedIndex: { type: Number, default: -1 },
    searchSelectableEntries: { type: Array, default: () => [] },
    toggleSearchSection: { type: Function, required: true },
    selectSearchResult: { type: Function, required: true },
    searchError: { type: String, default: "" },
    searchResults: { type: Array, default: () => [] },
    rootNotes: { type: Array, default: () => [] },
    selectNote: { type: Function, required: true },
    loading: { type: Boolean, default: false },
    loadError: { type: String, default: "" },
});
</script>

<style scoped src="../views/styles/notesview/layout.css"></style>
<style scoped src="../views/styles/notesview/sidebar.css"></style>
<style scoped src="../views/styles/notesview/mobile.css"></style>
<style scoped src="../views/styles/notesview/theme-overrides.css"></style>
