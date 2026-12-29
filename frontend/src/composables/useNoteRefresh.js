import { isLazyChildren } from "../note-types/registry.js";

// Note-list, ancestor, and selected/thread refresh workflows. Refs and
// cross-composable callbacks are injected; pushURL is late-bound by the view.
export function useNoteRefresh({
    token,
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
    pushURL,
}) {
    async function loadNotes() {
        loading.value = true;
        loadError.value = "";
        try {
            notes.value = await fetchNotes(token.value);
        } catch (e) {
            loadError.value = e?.message || String(e);
        } finally {
            loading.value = false;
        }
    }

    async function loadAncestors(noteId) {
        if (!noteId) {
            ancestors.value = [];
            return;
        }
        try {
            ancestors.value = await fetchAncestors(token.value, noteId);
        } catch {
            ancestors.value = [];
        }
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
            const full = await fetchNote(token.value, noteId);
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
            const full = await fetchNote(token.value, noteId);
            if (threadNote.value?.id !== noteId) return;
            applyThreadDetail(full);
            if (
                threadChildrenLoaded.value ||
                !isLazyChildren((full.type || "standard") ?? "standard")
            ) {
                await loadThreadChildren();
            }
            try {
                threadAncestors.value = await fetchAncestors(token.value, noteId);
            } catch {
                threadAncestors.value = [];
            }
        } catch (e) {
            if (threadNote.value?.id !== noteId) return;
            if ((e?.message || "").includes("not found")) {
                if (threadEditActive.value) {
                    threadSaveError.value =
                        "This note was deleted remotely. Copy your draft before closing it.";
                    return;
                }
                closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
            }
        }
    }

    return {
        loadNotes,
        loadAncestors,
        refreshSelectedCollections,
        refreshSelectedInPlace,
        refreshThreadNoteInPlace,
    };
}
