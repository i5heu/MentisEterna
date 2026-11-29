<template>
    <div class="link-search-popup" :style="popupStyle">
        <div v-if="!query.trim()" class="link-search-status">
            Start typing to search notes…
        </div>
        <div v-if="statusMessage" class="link-search-status">
            {{ statusMessage }}
        </div>
        <template v-for="section in sections" :key="section.key">
            <button
                type="button"
                class="link-search-section-header"
                :class="{
                    collapsed: section.collapsed,
                    highlighted:
                        keyboardMode &&
                        highlightIndex >= 0 &&
                        selectableEntries[highlightIndex]?.kind ===
                            'section' &&
                        selectableEntries[highlightIndex]?.key === section.key,
                }"
                @click="$emit('toggle-section', section.key)"
            >
                <span class="link-search-section-heading">
                    <span class="link-search-caret">{{
                        section.collapsed ? "▸" : "▾"
                    }}</span>
                    <span>{{ section.label }}</span>
                </span>
                <span>{{ section.items.length }}</span>
            </button>
            <template v-for="item in section.items" :key="item.key">
            <div
                v-if="!section.collapsed"
                class="link-search-item"
                :class="{
                    highlighted:
                        keyboardMode &&
                        highlightIndex >= 0 &&
                        selectableEntries[highlightIndex]?.kind ===
                            'result' &&
                        selectableEntries[highlightIndex]?.item?.key ===
                            item.key,
                }"
                @click="$emit('select-result', item.result)"
                @mouseenter="$emit('hover-index', item.flatIndex)"
            >
                <div class="link-search-body">
                    <span class="link-search-title-row">
                        <span class="link-search-title">{{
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
                                noteTypeLabel(item.result.type, typeOptions)
                            }}
                        </span>
                    </span>
                    <span
                        v-if="item.result.path"
                        class="link-search-meta"
                        >{{ item.result.path }}</span
                    >
                    <span
                        v-if="item.result.tags && item.result.tags.length"
                        class="link-search-meta"
                        >{{ formatSearchTags(item.result.tags) }}</span
                    >
                </div>
                <span class="link-search-relevance">{{
                    relevancePct(item.result.distance)
                }}</span>
            </div>
            </template>
        </template>
        <div
            v-if="!searching && query.trim() && results.length === 0"
            class="link-search-status"
        >
            No notes found
        </div>
    </div>
</template>

<script setup>
// The [[ link-search popup, rendered over the body editor and the reply
// composers. One component replaces the three identical template copies that
// used to live in NotesView.vue; all state comes in via props (owned by
// useNoteLinkSearch in the view).
import {
    formatSearchTags,
    noteTypeLabel,
    relevancePct,
} from "../views/notesViewSearch.js";
import { getTypeOptions } from "../note-types/registry.js";

// Label lookup for result type chips (the popup has no picker in scope).
const typeOptions = getTypeOptions();

defineProps({
    // Popup position/size (computed by useNoteLinkSearch)
    popupStyle: { type: Object, default: null },
    query: { type: String, default: "" },
    statusMessage: { type: String, default: "" },
    // Collapsible result sections (buildSectionGroups output)
    sections: { type: Array, default: () => [] },
    keyboardMode: { type: Boolean, default: false },
    highlightIndex: { type: Number, default: -1 },
    selectableEntries: { type: Array, default: () => [] },
    searching: { type: Boolean, default: false },
    results: { type: Array, default: () => [] },
});

defineEmits(["toggle-section", "select-result", "hover-index"]);
</script>

<style scoped>
.link-search-popup {
    position: absolute;
    width: 340px;
    max-width: min(340px, calc(100% - 16px));
    max-height: 260px;
    overflow-y: auto;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 4px;
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.22);
    z-index: 50;
}

.link-search-section-header {
    width: 100%;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.5rem 0.85rem;
    font-size: 0.68rem;
    font-weight: 800;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    color: color-mix(in srgb, var(--accent-teal) 70%, var(--font-color-secondary));
    background: linear-gradient(
        180deg,
        color-mix(in srgb, var(--accent-teal) 12%, rgba(63, 224, 207, 0.03)),
        rgba(63, 224, 207, 0.03)
    );
    border: none;
    border-top: 1px solid var(--border-color);
    cursor: pointer;
    text-align: left;
}

.link-search-section-header:first-of-type {
    border-top: none;
}

.link-search-section-heading {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
}

.link-search-caret {
    color: var(--accent-teal);
}

.link-search-item {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.8rem;
    padding: 0.65rem 0.85rem;
    cursor: pointer;
    border-bottom: 1px solid var(--border-color);
    font-size: 0.85rem;
    transition:
        background 0.12s,
        box-shadow 0.12s,
        outline-color 0.12s;
}

.link-search-item:last-child {
    border-bottom: none;
}

.link-search-item:hover {
    background: rgba(63, 224, 207, 0.05);
}

.link-search-section-header.highlighted {
    box-shadow: inset 4px 0 0 var(--tag-bg-color);
    outline: 1px solid rgba(255, 179, 71, 0.35);
    background: rgba(255, 179, 71, 0.1);
    color: var(--font-color);
}

.link-search-item.highlighted {
    background: rgba(255, 179, 71, 0.1);
    color: var(--font-color);
    box-shadow: inset 4px 0 0 var(--tag-bg-color);
    outline: 1px solid rgba(255, 179, 71, 0.35);
}

.link-search-item.highlighted .link-search-meta,
.link-search-item.highlighted .link-search-relevance {
    color: rgba(203, 232, 220, 0.92);
}

.link-search-body {
    display: flex;
    flex-direction: column;
    gap: 0.18rem;
    min-width: 0;
    flex: 1;
}

.link-search-title-row {
    display: flex;
    align-items: center;
    gap: 0.4rem;
}

.link-search-title {
    font-weight: 600;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
    flex: 1;
}

.link-search-meta {
    font-size: 0.72rem;
    color: var(--date-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.link-search-relevance {
    color: var(--font-color-secondary);
    font-size: 0.75rem;
    flex-shrink: 0;
    margin-left: 0.5rem;
    padding-top: 0.05rem;
}

.link-search-status {
    padding: 0.65rem 0.85rem;
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    text-align: center;
}

/* Type chip — same rule as the sidebar search results (kept in NotesView) */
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
</style>
