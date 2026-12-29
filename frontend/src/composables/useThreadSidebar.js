import { computed, ref, watch } from "vue";
import { getDefaultChildType, isLazyChildren } from "../note-types/registry.js";

// Double-tap Control opens the thread note in the main view.
const DOUBLE_CONTROL_OPEN_MS = 350;

// The thread sidebar (right pane): shows one note's thread — the note itself,
// its children as chat replies, breadcrumbs, and a reply composer. Ctrl-tap
// detection lives here too (window-level listeners are wired by the shell).
//
// `linkHintActive()` / `hideHints()` / `pushURL()` are late-bound wrappers for
// things wired after this composable ([[ link hints, URL sync).
export function useThreadSidebar({
    token,
    fetchNote,
    fetchChildren,
    fetchAncestors,
    createNote,
    updateNote,
    loadNotes,
    afterThreadSave,
    children,
    saveError,
    selectNote,
    linkHintActive,
    hideHints,
    pushURL,
}) {
    const threadNote = ref(null); // the note whose thread is shown in the right sidebar
    const threadRendererKey = ref(0);
    const threadChildren = ref([]);
    const threadChildrenLoading = ref(false);
    const threadChildrenLoaded = ref(false);
    const threadAncestors = ref([]);
    const threadReplyTitle = ref("");
    const threadReplyBody = ref("");
    const threadSendingReply = ref(false);

    // One inline title/body draft at a time. Plugin config is deliberately
    // not edited here; saves send custom_data=null so the server preserves it.
    const threadEditNoteID = ref(null);
    const threadEditTitle = ref("");
    const threadEditBody = ref("");
    const threadEditMetadata = ref(null);
    const threadSaving = ref(false);
    const threadSaveError = ref("");
    const threadEditActive = computed(() => threadEditNoteID.value !== null);
    const threadDirty = computed(() => {
        const metadata = threadEditMetadata.value;
        if (!metadata) return false;
        return (
            threadEditTitle.value !== metadata.originalTitle ||
            threadEditBody.value !== metadata.originalBody
        );
    });
    let threadEditSequence = 0;
    let expectedThreadNoteID;

    let threadSidebarCtrlTapArmed = false;
    let lastThreadSidebarCtrlTapAt = 0;
    let threadSidebarCtrlChordUsed = false;

    const canSendThreadReply = computed(
        () =>
            Boolean(threadNote.value?.id) &&
            !threadSendingReply.value &&
            hasReplyDraft(threadReplyTitle.value, threadReplyBody.value),
    );

    function resetThreadEdit() {
        threadEditNoteID.value = null;
        threadEditTitle.value = "";
        threadEditBody.value = "";
        threadEditMetadata.value = null;
        threadSaving.value = false;
        threadSaveError.value = "";
    }

    function invalidateThreadEdit() {
        threadEditSequence += 1;
        resetThreadEdit();
    }

    function confirmDiscardThreadEdit() {
        if (!threadDirty.value) return true;
        return window.confirm("Discard unsaved changes in this thread note?");
    }

    function hasUnsavedThreadChanges() {
        return threadDirty.value;
    }

    function confirmLeaveThread() {
        return confirmDiscardThreadEdit();
    }

    async function startThreadEdit(note) {
        if (!note?.id || threadSaving.value) return false;
        if (!confirmDiscardThreadEdit()) return false;
        invalidateThreadEdit();
        const sequence = threadEditSequence;
        try {
            // Child feed rows are summaries. Fetch the full detail so tags and
            // plugin-owned fields survive the title/body-only update.
            const full = await fetchNote(token.value, note.id);
            if (sequence !== threadEditSequence) return false;
            threadEditTitle.value = full.title || "";
            threadEditBody.value = full.body || "";
            threadEditMetadata.value = {
                rootID: threadNote.value?.id ?? full.id,
                originalTitle: full.title || "",
                originalBody: full.body || "",
                parentID: full.parent_id ?? null,
                type: full.type || "standard",
                tags: Array.isArray(full.tags) ? [...full.tags] : [],
            };
            // Set the id last so live-sync watches see a fully hydrated draft.
            threadEditNoteID.value = full.id;
            return true;
        } catch (e) {
            if (sequence === threadEditSequence) {
                threadSaveError.value = e?.message || String(e);
            }
            return false;
        }
    }

    function cancelThreadEdit({ skipDirtyCheck = false } = {}) {
        if (threadSaving.value && !skipDirtyCheck) return false;
        if (!skipDirtyCheck && !confirmDiscardThreadEdit()) return false;
        invalidateThreadEdit();
        return true;
    }

    async function saveThreadEdit() {
        const metadata = threadEditMetadata.value;
        const noteID = threadEditNoteID.value;
        if (!metadata || !noteID || threadSaving.value) return false;
        const sequence = ++threadEditSequence;
        const rootID = metadata.rootID;
        threadSaving.value = true;
        threadSaveError.value = "";
        try {
            const updated = await updateNote(
                token.value,
                noteID,
                threadEditTitle.value,
                threadEditBody.value,
                metadata.parentID,
                metadata.type,
                null,
                metadata.tags,
            );
            await loadNotes();
            if (sequence !== threadEditSequence) return true;

            if (threadNote.value?.id === rootID) {
                if (noteID === rootID) {
                    applyThreadDetail(updated);
                    try {
                        const ancestors = await fetchAncestors(token.value, rootID);
                        if (sequence !== threadEditSequence) return true;
                        threadAncestors.value = ancestors;
                    } catch {
                        if (sequence === threadEditSequence) {
                            threadAncestors.value = [];
                        }
                    }
                } else {
                    const index = threadChildren.value.findIndex(
                        (child) => child.id === noteID,
                    );
                    if (index === -1) {
                        await loadThreadChildren();
                    } else {
                        const previous = threadChildren.value[index];
                        threadChildren.value[index] = {
                            ...previous,
                            ...updated,
                            child_count: previous.child_count,
                        };
                    }
                    if (sequence !== threadEditSequence) return true;
                }
            }

            resetThreadEdit();
            await afterThreadSave?.(updated);
            return true;
        } catch (e) {
            if (sequence === threadEditSequence) {
                threadSaveError.value = e?.message || String(e);
            }
            return false;
        } finally {
            if (sequence === threadEditSequence) {
                threadSaving.value = false;
            }
        }
    }

    // Direct threadNote assignments in the shell also invalidate drafts and
    // any in-flight save response when the visible thread changes. Internal
    // detail application is expected and must not cancel its own open/save.
    watch(
        () => threadNote.value?.id,
        (newID, oldID) => {
            if (newID === oldID) return;
            if (newID === expectedThreadNoteID) {
                expectedThreadNoteID = undefined;
                resetThreadEdit();
                return;
            }
            expectedThreadNoteID = undefined;
            invalidateThreadEdit();
        },
        { flush: "sync" },
    );

    function applyThreadDetail(detail, { remount = true } = {}) {
        if (!detail) return;
        expectedThreadNoteID = detail.id;
        threadNote.value = detail;
        if (remount) {
            threadRendererKey.value += 1;
        }
    }

    function hasReplyDraft(title, body) {
        return Boolean(String(title || "").trim() || String(body || "").trim());
    }

    async function loadThreadChildren() {
        const noteID = threadNote.value?.id;
        if (!noteID) return;
        threadChildrenLoading.value = true;
        try {
            const loaded = await fetchChildren(token.value, noteID);
            if (threadNote.value?.id !== noteID) return;
            threadChildren.value = loaded;
        } catch {
            if (threadNote.value?.id === noteID) {
                threadChildren.value = [];
            }
        } finally {
            if (threadNote.value?.id === noteID) {
                threadChildrenLoading.value = false;
                threadChildrenLoaded.value = true;
            }
        }
    }

    async function openThreadSidebar(
        note,
        { updateURL = true, skipDirtyCheck = false } = {},
    ) {
        if (threadSaving.value) return false;
        if (!skipDirtyCheck && !confirmDiscardThreadEdit()) return false;
        invalidateThreadEdit();
        const openSequence = threadEditSequence;
        // Fetch the full enriched note so plugin data is available for rendering.
        try {
            const full = await fetchNote(token.value, note.id);
            if (openSequence !== threadEditSequence) return false;
            applyThreadDetail(full);
        } catch {
            if (openSequence !== threadEditSequence) return false;
            applyThreadDetail(note);
        }
        threadReplyTitle.value = "";
        threadReplyBody.value = "";
        const noteTypeVal = threadNote.value?.type || "standard";
        if (isLazyChildren(noteTypeVal)) {
            threadChildren.value = [];
            threadChildrenLoaded.value = false;
        } else {
            threadChildrenLoading.value = true;
            try {
                const loaded = await fetchChildren(token.value, note.id);
                if (openSequence !== threadEditSequence) return false;
                threadChildren.value = loaded;
            } catch {
                if (openSequence !== threadEditSequence) return false;
                threadChildren.value = [];
            } finally {
                if (openSequence === threadEditSequence) {
                    threadChildrenLoading.value = false;
                    threadChildrenLoaded.value = true;
                }
            }
        }
        // Load ancestors for breadcrumb
        try {
            const ancestors = await fetchAncestors(token.value, note.id);
            if (openSequence !== threadEditSequence) return false;
            threadAncestors.value = ancestors;
        } catch {
            if (openSequence !== threadEditSequence) return false;
            threadAncestors.value = [];
        }
        if (openSequence !== threadEditSequence) return false;
        if (updateURL) {
            pushURL();
        }
        return true;
    }

    function closeThreadSidebar({ updateURL = true, skipDirtyCheck = false } = {}) {
        if (threadSaving.value && !skipDirtyCheck) return false;
        if (!skipDirtyCheck && !confirmDiscardThreadEdit()) return false;
        invalidateThreadEdit();
        threadNote.value = null;
        threadChildren.value = [];
        threadAncestors.value = [];
        if (updateURL) {
            pushURL();
        }
        return true;
    }

    async function sendThreadReply() {
        if (threadSendingReply.value) return;
        if (!threadNote.value?.id) return;
        if (!hasReplyDraft(threadReplyTitle.value, threadReplyBody.value)) return;
        threadSendingReply.value = true;
        try {
            const childType = getDefaultChildType(threadNote.value.type);
            const child = await createNote(
                token.value,
                threadReplyTitle.value,
                threadReplyBody.value,
                threadNote.value.id,
                childType,
            );
            // Reload the note list so sort order is correct.
            await loadNotes();
            threadChildrenLoaded.value = true;
            threadChildren.value.push(child);
            threadReplyTitle.value = "";
            threadReplyBody.value = "";
            // Update the child_count on the original child in the main children list
            const idx = children.value.findIndex(
                (c) => c.id === threadNote.value.id,
            );
            if (idx !== -1 && children.value[idx].child_count != null) {
                children.value[idx] = {
                    ...children.value[idx],
                    child_count: children.value[idx].child_count + 1,
                };
            }
        } catch (e) {
            saveError.value = e.message;
        } finally {
            threadSendingReply.value = false;
        }
    }

    function selectThreadChild(child) {
        // Open the child's thread in the sidebar (drill down)
        openThreadSidebar(child);
    }

    // --- double-tap Control opens the thread note in the main view ---

    function resetThreadSidebarCtrlTapState() {
        threadSidebarCtrlTapArmed = false;
        lastThreadSidebarCtrlTapAt = 0;
        threadSidebarCtrlChordUsed = false;
    }

    function onThreadSidebarCtrlKeyDown(event) {
        if (linkHintActive()) return;
        if (event.key === "Control") {
            if (
                event.repeat ||
                event.altKey ||
                event.metaKey ||
                event.shiftKey ||
                !threadNote.value
            ) {
                return;
            }

            const now = Date.now();
            if (
                threadSidebarCtrlTapArmed &&
                now - lastThreadSidebarCtrlTapAt <= DOUBLE_CONTROL_OPEN_MS
            ) {
                hideHints();
                resetThreadSidebarCtrlTapState();
                selectNote(threadNote.value);
            }
            return;
        }

        if (event.ctrlKey) {
            resetThreadSidebarCtrlTapState();
            threadSidebarCtrlChordUsed = true;
        }
    }

    function onThreadSidebarCtrlKeyUp(event) {
        if (linkHintActive() || event.key !== "Control") return;
        if (
            event.altKey ||
            event.metaKey ||
            event.shiftKey ||
            !threadNote.value ||
            threadSidebarCtrlChordUsed
        ) {
            resetThreadSidebarCtrlTapState();
            return;
        }

        threadSidebarCtrlTapArmed = true;
        lastThreadSidebarCtrlTapAt = Date.now();
    }

    function onThreadSidebarCtrlBlur() {
        resetThreadSidebarCtrlTapState();
    }

    return {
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
        loadThreadChildren,
        openThreadSidebar,
        closeThreadSidebar,
        sendThreadReply,
        selectThreadChild,
        onThreadSidebarCtrlKeyDown,
        onThreadSidebarCtrlKeyUp,
        onThreadSidebarCtrlBlur,
    };
}
