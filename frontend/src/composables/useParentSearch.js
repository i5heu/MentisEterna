import { computed, ref } from "vue";
import {
    abortSearchRequest,
    buildSectionGroups,
    flattenVisibleSectionGroups,
    runStreamedSearch,
    setCollapsedSection,
    toggleCollapsedSection,
} from "../views/notesViewSearch.js";

// Parent picker for the note being edited: streamed search over all notes
// (excluding the note itself), collapsible result sections, keyboard
// navigation, and select/clear actions that mutate `selected.parent_id`.
export function useParentSearch({
    token,
    streamSearchNotes,
    selected,
    notes,
    dirty,
    ancestors,
    handleArrowShortcut,
    handleEnterShortcut,
}) {
    const parentSearch = ref("");
    const parentSearchSections = ref([]);
    const parentSearchCollapsedSections = ref({});
    const parentSearchStatusMessage = ref("");
    const parentSearching = ref(false);
    const showParentPicker = ref(false);
    const parentSearchActive = ref(false);
    const parentKeyboardMode = ref(false);
    const parentHighlightedIndex = ref(-1);
    let parentSearchTimeout = null;
    const parentSearchRequest = { controller: null };

    const parentSectionGroups = computed(() =>
        buildSectionGroups(parentSearchSections.value, {
            collapsedMap: parentSearchCollapsedSections.value,
        }),
    );
    const parentOptions = computed(() =>
        flattenVisibleSectionGroups(parentSectionGroups.value),
    );
    const parentSelectableEntries = computed(() => {
        const entries = [];
        for (const section of parentSectionGroups.value) {
            entries.push({
                kind: "section",
                key: section.key,
                collapsed: section.collapsed,
                section,
            });
            if (!section.collapsed) {
                for (const item of section.items) {
                    entries.push({
                        kind: "result",
                        key: item.key,
                        item,
                        section,
                    });
                }
            }
        }
        return entries;
    });

    // Reset the picker when a note is opened: abort any in-flight request,
    // clear results, and prefill the input with the current parent's title.
    function populateParentSearch(note) {
        abortSearchRequest(parentSearchRequest);
        parentSearchActive.value = false;
        parentKeyboardMode.value = false;
        parentHighlightedIndex.value = -1;
        parentSearchSections.value = [];
        parentSearchCollapsedSections.value = {};
        parentSearchStatusMessage.value = "";
        if (note?.parent_id) {
            const p = notes.value.find((n) => n.id === note.parent_id);
            parentSearch.value = p ? p.title : "";
        } else {
            parentSearch.value = "";
        }
    }

    // Full reset for a brand-new note.
    function resetParentSearch() {
        parentSearch.value = "";
        parentSearchActive.value = false;
        parentKeyboardMode.value = false;
        parentHighlightedIndex.value = -1;
        parentSearchSections.value = [];
        parentSearchCollapsedSections.value = {};
        parentSearchStatusMessage.value = "";
        showParentPicker.value = false;
    }

    function onParentSearchInput() {
        parentSearchActive.value = Boolean(parentSearch.value.trim());
        parentKeyboardMode.value = false;
        parentHighlightedIndex.value = -1;
        clearTimeout(parentSearchTimeout);
        parentSearchTimeout = setTimeout(doParentSearch, 200);
    }

    async function doParentSearch() {
        const q = parentSearch.value.trim();
        parentSearchCollapsedSections.value = {};
        await runStreamedSearch({
            query: q,
            token: token.value,
            streamSearchNotes,
            sectionsRef: parentSearchSections,
            statusRef: parentSearchStatusMessage,
            searchingRef: parentSearching,
            requestStore: parentSearchRequest,
            filterResult: (result) => result.id !== selected.value?.id,
            onFirstResult: () => {
                if (
                    parentHighlightedIndex.value < 0 &&
                    parentOptions.value.length > 0
                ) {
                    parentHighlightedIndex.value = 0;
                }
            },
            onReset: () => {
                parentSearchSections.value = [];
                parentSearchCollapsedSections.value = {};
                parentKeyboardMode.value = false;
                parentHighlightedIndex.value = -1;
            },
            onDone: () => {
                parentSearchStatusMessage.value = "";
            },
        });
    }

    function selectParent(note) {
        selected.value = { ...selected.value, parent_id: note.id };
        parentSearch.value = note.title;
        parentSearchActive.value = false;
        parentSearchStatusMessage.value = "";
        abortSearchRequest(parentSearchRequest);
        showParentPicker.value = true;
        dirty.value = true;
    }

    function clearParent() {
        selected.value = { ...selected.value, parent_id: null };
        parentSearch.value = "";
        parentSearchActive.value = false;
        parentKeyboardMode.value = false;
        parentHighlightedIndex.value = -1;
        ancestors.value = [];
        parentSearchSections.value = [];
        parentSearchCollapsedSections.value = {};
        parentSearchStatusMessage.value = "";
        abortSearchRequest(parentSearchRequest);
        dirty.value = true;
    }

    function toggleParentSearchSection(key) {
        toggleCollapsedSection(parentSearchCollapsedSections, key);
        parentHighlightedIndex.value = -1;
    }

    function selectableParentEntryKeyForIndex(index) {
        const entry = parentSelectableEntries.value[index];
        if (!entry) return "";
        if (entry.kind === "section") {
            return entry.key || "";
        }
        return entry.section?.key || "";
    }

    function collapseActiveParentSection() {
        if (!parentKeyboardMode.value || parentHighlightedIndex.value < 0) {
            return false;
        }
        const entry = parentSelectableEntries.value[parentHighlightedIndex.value];
        const key = entry?.kind === "section" ? entry.key : entry?.section?.key;
        if (!key || parentSearchCollapsedSections.value?.[key]) return false;
        setCollapsedSection(parentSearchCollapsedSections, key, true);
        parentHighlightedIndex.value = parentSelectableEntries.value.findIndex(
            (candidate) => candidate.kind === "section" && candidate.key === key,
        );
        return parentHighlightedIndex.value >= 0;
    }

    function expandActiveParentSection() {
        if (!parentKeyboardMode.value || parentHighlightedIndex.value < 0) {
            return false;
        }
        const entry = parentSelectableEntries.value[parentHighlightedIndex.value];
        const key = entry?.kind === "section" ? entry.key : entry?.section?.key;
        if (!key || !parentSearchCollapsedSections.value?.[key]) return false;
        setCollapsedSection(parentSearchCollapsedSections, key, false);
        parentHighlightedIndex.value = parentSelectableEntries.value.findIndex(
            (candidate) => candidate.kind === "section" && candidate.key === key,
        );
        return parentHighlightedIndex.value >= 0;
    }

    // Keys the parent input owns while it is focused: arrows move the dropdown
    // selection (shared list-keyboard handlers), left/right collapse/expand.
    function onParentFieldKeydown(event) {
        if (event.altKey || event.ctrlKey || event.metaKey) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            parentKeyboardMode.value = true;
            handleArrowShortcut(event);
            return;
        }
        if (event.key === "Enter") {
            handleEnterShortcut(event);
            return;
        }
        if (!parentKeyboardMode.value) {
            return;
        }
        if (event.key === "ArrowLeft") {
            event.preventDefault();
            collapseActiveParentSection();
            return;
        }
        if (event.key === "ArrowRight") {
            event.preventDefault();
            expandActiveParentSection();
        }
    }

    function dispose() {
        clearTimeout(parentSearchTimeout);
        abortSearchRequest(parentSearchRequest);
    }

    return {
        parentSearch,
        parentSearchSections,
        parentSearchCollapsedSections,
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
        doParentSearch,
        selectParent,
        clearParent,
        toggleParentSearchSection,
        selectableParentEntryKeyForIndex,
        collapseActiveParentSection,
        expandActiveParentSection,
        onParentFieldKeydown,
        dispose,
    };
}
