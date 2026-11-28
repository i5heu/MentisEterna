import { computed, ref, watch } from "vue";
import {
    abortSearchRequest,
    buildSectionGroups,
    flattenVisibleSectionGroups,
    normalizeSearchTypes,
    noteTypeLabel,
    parseSearchMode,
    runStreamedSearch,
    sectionKeyForFlatIndex,
    setCollapsedSection,
    toggleCollapsedSection,
} from "../views/notesViewSearch.js";

// Sidebar note search: query state, streamed results grouped into collapsible
// sections, the note-type picker, keyboard selection mode, and the debounced
// search itself. `rootNotes` is the fallback list when no query is active.
//
// `searchInputEl` is the sidebar search input template ref (for focus
// restores); `handleArrowShortcut` / `handleEnterShortcut` are the shared
// list-keyboard handlers (see useSearchListKeyboard).
export function useNoteSearch({
    token,
    streamSearchNotes,
    typeOptions,
    rootNotes,
    searchInputEl,
    handleArrowShortcut,
    handleEnterShortcut,
}) {
    const searchQuery = ref("");
    const searchSections = ref([]);
    const searchCollapsedSections = ref({});
    const searchStatusMessage = ref("");
    const searchError = ref("");
    const searching = ref(false);
    const highlightedIndex = ref(-1);
    const searchKeyboardMode = ref(false);
    const searchSelectedTypes = ref(["standard"]);
    const activeSearchSectionKey = ref("");
    let searchTimeout = null;
    const searchRequest = { controller: null };

    const allSearchTypeValues = computed(() =>
        typeOptions.map((opt) => opt.value),
    );
    const searchMode = computed(() =>
        parseSearchMode(searchQuery.value, searchSelectedTypes.value),
    );
    const hasSidebarSearch = computed(() => Boolean(searchMode.value.query));
    const searchSectionGroups = computed(() =>
        buildSectionGroups(searchSections.value, {
            collapsedMap: searchCollapsedSections.value,
        }),
    );
    const searchResults = computed(() =>
        flattenVisibleSectionGroups(searchSectionGroups.value),
    );
    const searchTypePickerVisible = computed(
        () => searchMode.value.useTypePicker,
    );
    const searchSelectableEntries = computed(() => {
        const entries = [];
        for (const section of searchSectionGroups.value) {
            if (section.collapsed) {
                entries.push({
                    kind: "section",
                    key: section.key,
                    collapsed: true,
                    section,
                });
                continue;
            }
            for (const item of section.items) {
                entries.push({
                    kind: "result",
                    key: item.key,
                    item,
                    section,
                });
            }
        }
        return entries;
    });

    // The list currently shown in the sidebar (search results or root notes)
    const sidebarList = computed(() => {
        if (hasSidebarSearch.value) {
            return searchKeyboardMode.value
                ? searchSelectableEntries.value
                : searchResults.value;
        }
        return rootNotes.value;
    });

    const searchFilterSummary = computed(() => {
        if (!searchQuery.value.trim()) return "";
        if (searchMode.value.tagOnly) {
            return "Tag-only search. Add .i to choose note types or .a for all.";
        }
        if (searchMode.value.includeAllTypes) {
            return "Including all note types.";
        }
        if (searchMode.value.useTypePicker) {
            const labels = searchMode.value.types.map((type) =>
                noteTypeLabel(type, typeOptions),
            );
            if (labels.length <= 3) {
                return `Including: ${labels.join(", ")}`;
            }
            return `Including ${labels.length} note types.`;
        }
        return "Searching standard notes only. Add .i to choose note types or .a for all.";
    });

    // When the type picker appears, seed it with a sane default selection.
    watch(searchTypePickerVisible, (visible) => {
        if (visible && searchSelectedTypes.value.length === 0) {
            searchSelectedTypes.value = ["standard"];
        }
    });

    function setSearchTypes(types) {
        searchSelectedTypes.value = normalizeSearchTypes(types);
        onSearchInput();
    }

    function toggleSearchType(type, enabled) {
        const next = new Set(searchSelectedTypes.value);
        if (enabled) {
            next.add(type);
        } else {
            next.delete(type);
        }
        searchSelectedTypes.value = Array.from(next);
        if (searchSelectedTypes.value.length === 0) {
            searchSelectedTypes.value = ["standard"];
        }
        onSearchInput();
    }

    function toggleSearchSection(key) {
        activeSearchSectionKey.value = key || "";
        toggleCollapsedSection(searchCollapsedSections, key);
        highlightedIndex.value = -1;
    }

    function selectableEntryKeyForIndex(index) {
        const entry = searchSelectableEntries.value[index];
        if (!entry) return "";
        if (entry.kind === "section") {
            return entry.key || "";
        }
        return entry.section?.key || "";
    }

    function collapseActiveSearchSection() {
        if (!searchKeyboardMode.value || highlightedIndex.value < 0) {
            return false;
        }
        const entry = searchSelectableEntries.value[highlightedIndex.value];
        const key =
            entry?.kind === "section"
                ? entry.key
                : entry?.section?.key || activeSearchSectionKey.value;
        if (!key || searchCollapsedSections.value?.[key]) return false;
        activeSearchSectionKey.value = key;
        setCollapsedSection(searchCollapsedSections, key, true);
        highlightedIndex.value = searchSelectableEntries.value.findIndex(
            (candidate) => candidate.kind === "section" && candidate.key === key,
        );
        return highlightedIndex.value >= 0;
    }

    function expandActiveSearchSection() {
        if (!searchKeyboardMode.value || highlightedIndex.value < 0) {
            return false;
        }
        const entry = searchSelectableEntries.value[highlightedIndex.value];
        const key =
            entry?.kind === "section"
                ? entry.key
                : entry?.section?.key || activeSearchSectionKey.value;
        if (!key || !searchCollapsedSections.value?.[key]) return false;
        activeSearchSectionKey.value = key;
        setCollapsedSection(searchCollapsedSections, key, false);
        highlightedIndex.value = searchSelectableEntries.value.findIndex(
            (candidate) =>
                candidate.kind === "result" && candidate.section?.key === key,
        );
        return highlightedIndex.value >= 0;
    }

    function exitSearchSelectionMode() {
        searchKeyboardMode.value = false;
        highlightedIndex.value = -1;
    }

    function focusSearchInput() {
        exitSearchSelectionMode();
        const input = searchInputEl.value || document.querySelector(".search-input");
        if (input) input.focus();
    }

    function clearSearchInput({ focus = false } = {}) {
        searchQuery.value = "";
        searchSections.value = [];
        searchCollapsedSections.value = {};
        activeSearchSectionKey.value = "";
        searchKeyboardMode.value = false;
        searchStatusMessage.value = "";
        searchError.value = "";
        abortSearchRequest(searchRequest);
        clearTimeout(searchTimeout);
        highlightedIndex.value = -1;
        if (focus) {
            requestAnimationFrame(() => {
                searchInputEl.value?.focus();
            });
        }
    }

    function onSearchInput() {
        clearTimeout(searchTimeout);
        searchTimeout = setTimeout(doSearch, 300);
        highlightedIndex.value = -1;
    }

    async function doSearch() {
        const mode = searchMode.value;
        const q = mode.query;
        searchCollapsedSections.value = {};
        activeSearchSectionKey.value = "";
        await runStreamedSearch({
            query: q,
            token: token.value,
            streamSearchNotes,
            types: mode.types,
            tagOnly: mode.tagOnly,
            sectionsRef: searchSections,
            statusRef: searchStatusMessage,
            searchingRef: searching,
            requestStore: searchRequest,
            errorRef: searchError,
            onFirstResult: () => {
                if (highlightedIndex.value < 0 && searchResults.value.length > 0) {
                    highlightedIndex.value = 0;
                }
            },
            onReset: () => {
                searchSections.value = [];
                searchCollapsedSections.value = {};
                activeSearchSectionKey.value = "";
                searchKeyboardMode.value = false;
                searchStatusMessage.value = "";
                highlightedIndex.value = -1;
            },
            onDone: () => {
                searchStatusMessage.value = "";
            },
        });
    }

    // Keys the search input owns while it is focused: arrows move the sidebar
    // selection (shared list-keyboard handlers), left/right collapse/expand the
    // highlighted section, any other key leaves keyboard selection mode.
    function onSearchFieldKeydown(event) {
        if (event.altKey || event.ctrlKey || event.metaKey) return;
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            searchKeyboardMode.value = true;
            handleArrowShortcut(event);
            return;
        }
        if (event.key === "Enter") {
            handleEnterShortcut(event);
            return;
        }
        if (!searchKeyboardMode.value) {
            return;
        }
        if (event.key === "ArrowLeft") {
            event.preventDefault();
            collapseActiveSearchSection();
            return;
        }
        if (event.key === "ArrowRight") {
            event.preventDefault();
            expandActiveSearchSection();
            return;
        }
        exitSearchSelectionMode();
    }

    // Latest index → active section key (used by the shared arrow handler to
    // track which section the highlight is in).
    function activeSectionKeyForIndex(index) {
        return searchKeyboardMode.value
            ? selectableEntryKeyForIndex(index)
            : sectionKeyForFlatIndex(searchSectionGroups.value, index);
    }

    function dispose() {
        clearTimeout(searchTimeout);
        abortSearchRequest(searchRequest);
    }

    return {
        searchQuery,
        searchSections,
        searchCollapsedSections,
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
        searchMode,
        hasSidebarSearch,
        sidebarList,
        searchTypePickerVisible,
        searchFilterSummary,
        setSearchTypes,
        toggleSearchType,
        toggleSearchSection,
        selectableEntryKeyForIndex,
        collapseActiveSearchSection,
        expandActiveSearchSection,
        exitSearchSelectionMode,
        focusSearchInput,
        clearSearchInput,
        onSearchInput,
        doSearch,
        onSearchFieldKeydown,
        activeSectionKeyForIndex,
        dispose,
    };
}
