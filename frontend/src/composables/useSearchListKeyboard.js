import { isEditableElement } from "./useKeyboardShortcuts.js";

// Shared list-keyboard dispatch for the three list contexts (sidebar search,
// parent picker, [[ link search): Escape closes the topmost panel, arrows
// move the highlight of the focused list, Enter activates it.
//
// All state comes in via `deps` — the composables that own it
// (useNoteSearch, useParentSearch, useNoteLinkSearch) plus a few view-level
// refs and the shell's note-opening functions.
export function useSearchListKeyboard({
    // link-search ([[ popup) — owned by useNoteLinkSearch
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
    // sidebar search — owned by useNoteSearch
    searchKeyboardMode,
    highlightedIndex,
    sidebarList,
    hasSidebarSearch,
    searchQuery,
    activeSearchSectionKey,
    activeSectionKeyForIndex,
    exitSearchSelectionMode,
    clearSearchInput,
    searchInputEl,
    toggleSearchSection,
    // parent picker — owned by useParentSearch
    parentKeyboardMode,
    parentSelectableEntries,
    parentOptions,
    parentHighlightedIndex,
    showParentPicker,
    toggleParentSearchSection,
    selectParent,
    // view-level panels + navigation (owned by the view shell)
    showHotkeys,
    showDeleteModal,
    showHistory,
    threadEditNoteID,
    cancelThreadEdit,
    threadNote,
    closeThreadSidebar,
    selectNote,
    selectSearchResult,
}) {
    function handleEscapeShortcut(event) {
        const active = document.activeElement;
        const inSearch = active?.classList.contains("search-input");

        if (linkHintMode.value) {
            event.preventDefault();
            closeLinkHintMode();
            return;
        }
        if (linkSearchVisible.value) {
            event.preventDefault();
            closeLinkSearch();
            return;
        }
        if (showHotkeys.value) {
            showHotkeys.value = false;
            return;
        }
        if (showDeleteModal.value) {
            showDeleteModal.value = false;
            return;
        }
        if (showHistory.value) {
            showHistory.value = false;
            return;
        }
        if (
            threadEditNoteID?.value != null &&
            isEditableElement(active) &&
            active?.closest?.(".editor-pane") &&
            !active?.closest?.(".thread-inline-editor")
        ) {
            return false;
        }
        if (
            threadEditNoteID?.value != null &&
            inSearch &&
            searchQuery.value.trim()
        ) {
            clearSearchInput();
            return;
        }
        if (threadEditNoteID?.value != null) {
            event.preventDefault();
            cancelThreadEdit?.();
            return;
        }
        if (threadNote.value) {
            closeThreadSidebar();
            return;
        }

        if (inSearch && searchQuery.value.trim()) {
            clearSearchInput();
            return;
        }
        if (highlightedIndex.value >= 0) {
            exitSearchSelectionMode();
            return;
        }
        if (isEditableElement(active)) {
            active.blur();
        }
    }

    // Scroll the element matching `selector` into view (highlight follow).
    function scrollHighlightedIntoView(selector) {
        requestAnimationFrame(() => {
            const el = document.querySelector(selector);
            if (el) el.scrollIntoView({ block: "nearest" });
        });
    }

    function handleArrowShortcut(event) {
        if (linkSearchOwnsFocus()) {
            const linkList = linkKeyboardMode.value
                ? linkSelectableEntries.value
                : linkSearchResults.value;
            if (linkList.length === 0) return;
            event.preventDefault();
            if (linkSearchIndex.value < 0) {
                linkSearchIndex.value =
                    event.key === "ArrowDown" ? 0 : linkList.length - 1;
            } else if (event.key === "ArrowDown") {
                linkSearchIndex.value =
                    (linkSearchIndex.value + 1) % linkList.length;
            } else {
                linkSearchIndex.value =
                    (linkSearchIndex.value - 1 + linkList.length) % linkList.length;
            }
            scrollHighlightedIntoView(
                linkKeyboardMode.value
                    ? ".link-search-section-header.highlighted, .link-search-item.highlighted"
                    : ".link-search-item.highlighted",
            );
            return;
        }

        const active = document.activeElement;
        const inSearch = active?.classList.contains("search-input");
        const inParentSearch = active?.classList.contains("parent-input");

        if (inParentSearch) {
            const list = parentKeyboardMode.value
                ? parentSelectableEntries.value
                : parentOptions.value;
            if (list.length === 0) return;
            event.preventDefault();
            showParentPicker.value = true;
            if (parentHighlightedIndex.value < 0) {
                parentHighlightedIndex.value =
                    event.key === "ArrowDown" ? 0 : list.length - 1;
            } else if (event.key === "ArrowDown") {
                parentHighlightedIndex.value =
                    (parentHighlightedIndex.value + 1) % list.length;
            } else {
                parentHighlightedIndex.value =
                    (parentHighlightedIndex.value - 1 + list.length) % list.length;
            }
            scrollHighlightedIntoView(
                parentKeyboardMode.value
                    ? ".parent-dropdown-section-label.highlighted, .parent-dropdown-item.highlighted"
                    : ".parent-dropdown-item.highlighted",
            );
            return;
        }

        if (!inSearch && isEditableElement(active)) {
            return;
        }
        if (hasSidebarSearch.value && !searchKeyboardMode.value) {
            searchKeyboardMode.value = true;
            highlightedIndex.value = -1;
        }

        const list = sidebarList.value;
        if (list.length === 0) return;
        event.preventDefault();
        if (highlightedIndex.value < 0) {
            highlightedIndex.value =
                event.key === "ArrowDown" ? 0 : list.length - 1;
        } else if (event.key === "ArrowDown") {
            highlightedIndex.value = (highlightedIndex.value + 1) % list.length;
        } else {
            highlightedIndex.value =
                (highlightedIndex.value - 1 + list.length) % list.length;
        }
        activeSearchSectionKey.value = activeSectionKeyForIndex(
            highlightedIndex.value,
        );
        scrollHighlightedIntoView(
            searchKeyboardMode.value
                ? ".search-section-header.highlighted, .search-note-item.highlighted"
                : ".note-item.highlighted",
        );
    }

    function handleEnterShortcut(event) {
        if (linkSearchOwnsFocus()) {
            const linkList = linkKeyboardMode.value
                ? linkSelectableEntries.value
                : linkSearchResults.value;
            if (
                linkList.length > 0 &&
                linkSearchIndex.value >= 0 &&
                linkSearchIndex.value < linkList.length
            ) {
                event.preventDefault();
                const item = linkList[linkSearchIndex.value];
                if (linkKeyboardMode.value && item?.kind === "section") {
                    toggleLinkSearchSection(item.key);
                } else {
                    const result = linkKeyboardMode.value
                        ? item?.item?.result
                        : item;
                    if (result) {
                        selectLinkResult(result);
                    }
                }
            }
            return;
        }

        const active = document.activeElement;
        const inSearch = active?.classList.contains("search-input");
        const inParentSearch = active?.classList.contains("parent-input");

        if (inParentSearch) {
            const list = parentKeyboardMode.value
                ? parentSelectableEntries.value
                : parentOptions.value;
            const idx =
                parentHighlightedIndex.value >= 0 ? parentHighlightedIndex.value : 0;
            if (idx < 0 || idx >= list.length) return;
            event.preventDefault();
            const item = list[idx];
            if (parentKeyboardMode.value && item?.kind === "section") {
                toggleParentSearchSection(item.key);
                return;
            }
            const result = parentKeyboardMode.value ? item?.item?.result : item;
            if (!result) return;
            selectParent(result);
            return;
        }

        if (!inSearch && isEditableElement(active)) {
            return;
        }

        const idx = inSearch
            ? highlightedIndex.value >= 0
                ? highlightedIndex.value
                : 0
            : highlightedIndex.value;
        if (idx < 0 || idx >= sidebarList.value.length) return;

        event.preventDefault();
        const item = sidebarList.value[idx];
        if (hasSidebarSearch.value) {
            if (searchKeyboardMode.value && item?.kind === "section") {
                toggleSearchSection(item.key);
                return;
            }
            const result = searchKeyboardMode.value ? item?.item?.result : item;
            if (!result) return;
            const preservedIndex = highlightedIndex.value;
            Promise.resolve(
                selectSearchResult(result, {
                    preserveHighlight: inSearch && searchKeyboardMode.value,
                    highlightIndex: preservedIndex,
                }),
            ).then((opened) => {
                if (!opened || !inSearch) return;
                requestAnimationFrame(() => {
                    searchInputEl.value?.focus();
                });
            });
        } else {
            selectNote(item);
        }
    }

    return { handleEscapeShortcut, handleArrowShortcut, handleEnterShortcut };
}
