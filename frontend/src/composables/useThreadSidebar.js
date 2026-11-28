import { computed, ref } from "vue";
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
    loadNotes,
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

    let threadSidebarCtrlTapArmed = false;
    let lastThreadSidebarCtrlTapAt = 0;
    let threadSidebarCtrlChordUsed = false;

    const canSendThreadReply = computed(
        () =>
            Boolean(threadNote.value?.id) &&
            !threadSendingReply.value &&
            hasReplyDraft(threadReplyTitle.value, threadReplyBody.value),
    );

    function applyThreadDetail(detail, { remount = true } = {}) {
        if (!detail) return;
        threadNote.value = detail;
        if (remount) {
            threadRendererKey.value += 1;
        }
    }

    function hasReplyDraft(title, body) {
        return Boolean(String(title || "").trim() || String(body || "").trim());
    }

    async function loadThreadChildren() {
        if (!threadNote.value?.id) return;
        threadChildrenLoading.value = true;
        try {
            threadChildren.value = await fetchChildren(
                token.value,
                threadNote.value.id,
            );
        } catch {
            threadChildren.value = [];
        } finally {
            threadChildrenLoading.value = false;
            threadChildrenLoaded.value = true;
        }
    }

    async function openThreadSidebar(note, { updateURL = true } = {}) {
        // Fetch the full enriched note so plugin data is available for rendering.
        try {
            applyThreadDetail(await fetchNote(token.value, note.id));
        } catch {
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
                threadChildren.value = await fetchChildren(token.value, note.id);
            } catch {
                threadChildren.value = [];
            } finally {
                threadChildrenLoading.value = false;
                threadChildrenLoaded.value = true;
            }
        }
        // Load ancestors for breadcrumb
        try {
            threadAncestors.value = await fetchAncestors(token.value, note.id);
        } catch {
            threadAncestors.value = [];
        }
        if (updateURL) {
            pushURL();
        }
    }

    function closeThreadSidebar({ updateURL = true } = {}) {
        threadNote.value = null;
        threadChildren.value = [];
        threadAncestors.value = [];
        if (updateURL) {
            pushURL();
        }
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
