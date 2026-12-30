import { computed, onMounted, onUnmounted, ref, watch } from "vue";
import {
    onEditBody,
    onEditSync,
    onLiveReady,
    onNotesChanged,
} from "../liveEvents.js";

const deviceId =
    typeof crypto !== "undefined" && crypto.randomUUID
        ? crypto.randomUUID()
        : `dev-${Math.random().toString(36).slice(2)}`;

const PRESENCE_TTL_MS = 30000;

export function useNotesLiveSync({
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
    refreshSidebarSearch,
    refreshSelectedCollections,
    refreshSelectedInPlace,
    refreshThreadNoteInPlace,
    applyInlineUploadResolution,
}) {
    const liveRefreshPending = ref(false);
    const threadRefreshPending = ref(false);
    const presence = ref({});
    const editingElsewhere = computed(() => {
        const id = selected.value?.id;
        if (!id) return false;
        const entry = presence.value[String(id)];
        return Boolean(entry && entry.editing && entry.device_id !== deviceId);
    });
    const threadEditingElsewhere = computed(() => {
        const id = threadEditNoteID.value;
        if (!id) return false;
        const entry = presence.value[String(id)];
        return Boolean(entry && entry.editing && entry.device_id !== deviceId);
    });

    let liveRefreshTimer = null;
    let liveRefreshRunning = false;
    let liveRefreshQueued = false;
    let liveRefreshFullRequested = false;
    let liveRefreshSelectedRequested = false;
    let liveRefreshThreadRequested = false;
    let presenceTimer = null;
    const offs = [];
    let editBodySendTimer = null;
    let lastEditBodySent = {};
    let threadEditBodySendTimer = null;
    let lastThreadEditBodySent = {};
    // Last body applied from a remote edit.body frame, per note. Remote
    // frames may only overwrite content that is clean or that they
    // themselves produced — never a locally-typed unsaved draft.
    const lastRemoteBody = {};
    const lastRemoteThreadBody = {};

    watch([isEditing, () => selected.value?.id], ([editing, noteID]) => {
        if (!noteID) return;
        sendLiveMessage({
            type: "edit.sync",
            note_id: Number(noteID),
            editing: Boolean(editing || threadEditNoteID.value === noteID),
            device_id: deviceId,
        });
    });

    watch(threadEditNoteID, (noteID, previousID) => {
        if (threadEditBodySendTimer) {
            clearTimeout(threadEditBodySendTimer);
            threadEditBodySendTimer = null;
        }
        lastThreadEditBodySent = {};
        if (
            previousID &&
            previousID !== noteID &&
            !(selected.value?.id === previousID && isEditing.value)
        ) {
            sendLiveMessage({
                type: "edit.sync",
                note_id: Number(previousID),
                editing: false,
                device_id: deviceId,
            });
        }
        if (noteID) {
            sendLiveMessage({
                type: "edit.sync",
                note_id: Number(noteID),
                editing: true,
                device_id: deviceId,
            });
        }
    });

    watch(editBody, (body) => {
        const noteID = selected.value?.id;
        if (!noteID || !isEditing.value) return;
        const key = String(noteID);
        if (body === lastEditBodySent[key]) return;
        if (editBodySendTimer) clearTimeout(editBodySendTimer);
        editBodySendTimer = setTimeout(() => {
            editBodySendTimer = null;
            lastEditBodySent[key] = body;
            sendLiveMessage({ type: "edit.body", note_id: Number(noteID), body });
        }, 300);
    });

    watch(threadEditBody, (body) => {
        const noteID = threadEditNoteID.value;
        if (!noteID) return;
        const key = String(noteID);
        if (body === lastThreadEditBodySent[key]) return;
        if (threadEditBodySendTimer) clearTimeout(threadEditBodySendTimer);
        threadEditBodySendTimer = setTimeout(() => {
            threadEditBodySendTimer = null;
            lastThreadEditBodySent[key] = body;
            sendLiveMessage({ type: "edit.body", note_id: Number(noteID), body });
        }, 300);
    });

    function applyRemoteBody(noteID, body, fromDeviceID) {
        const target = selected.value;
        if (!target || target.id !== noteID || fromDeviceID === deviceId) return;
        if (!isEditing.value) return;
        if (editBody.value === body) return;
        // Data-loss guard: never clobber a locally-typed unsaved draft with
        // a remote live-typing frame. Content that came from remote frames
        // itself (editBody still equals the last remote-applied body) may be
        // updated so live typing continues across frames.
        const key = String(noteID);
        if (dirty.value && editBody.value !== lastRemoteBody[key]) return;
        lastRemoteBody[key] = body;
        lastEditBodySent[key] = body;
        editBody.value = body;
        dirty.value = true;
    }

    function applyRemoteThreadBody(noteID, body, fromDeviceID) {
        if (threadEditNoteID.value !== noteID || fromDeviceID === deviceId) return;
        if (threadEditBody.value === body) return;
        // Same data-loss guard as the main editor: a locally-edited thread
        // draft is never overwritten by a remote frame.
        const key = String(noteID);
        if (threadDirty.value && threadEditBody.value !== lastRemoteThreadBody[key]) return;
        lastRemoteThreadBody[key] = body;
        lastThreadEditBodySent[key] = body;
        threadEditBody.value = body;
    }

    async function runLiveRefresh() {
        if (liveRefreshRunning) {
            liveRefreshQueued = true;
            return;
        }
        liveRefreshRunning = true;
        const refreshFull = liveRefreshFullRequested;
        const refreshSelected = refreshFull || liveRefreshSelectedRequested;
        const refreshThread = refreshFull || liveRefreshThreadRequested;
        liveRefreshFullRequested = false;
        liveRefreshSelectedRequested = false;
        liveRefreshThreadRequested = false;
        try {
            if (refreshFull) {
                await loadNotes();
                if (hasSidebarSearch.value) {
                    await refreshSidebarSearch();
                }
            }
            const selectedNoteID = selected.value?.id;
            if (refreshSelected && selectedNoteID) {
                if (activeUploads.value && activeUploads.value.length > 0) {
                    liveRefreshPending.value = false;
                } else if (dirty.value || saving.value) {
                    liveRefreshPending.value = true;
                    await refreshSelectedCollections(selectedNoteID);
                } else {
                    await refreshSelectedInPlace(selectedNoteID);
                }
            }
            if (refreshThread && threadNote.value?.id) {
                if (threadEditActive.value || threadSaving.value) {
                    threadRefreshPending.value = true;
                } else {
                    threadRefreshPending.value = false;
                    await refreshThreadNoteInPlace(threadNote.value.id);
                }
            }
        } finally {
            liveRefreshRunning = false;
            if (
                liveRefreshQueued ||
                liveRefreshFullRequested ||
                liveRefreshSelectedRequested ||
                liveRefreshThreadRequested
            ) {
                liveRefreshQueued = false;
                scheduleLiveRefresh();
            }
        }
    }

    function scheduleLiveRefresh({
        full = false,
        selected: refreshSelected = false,
        thread: refreshThread = false,
    } = {}) {
        liveRefreshFullRequested = liveRefreshFullRequested || full;
        liveRefreshSelectedRequested =
            liveRefreshSelectedRequested || refreshSelected;
        liveRefreshThreadRequested = liveRefreshThreadRequested || refreshThread;
        if (liveRefreshTimer) return;
        liveRefreshTimer = window.setTimeout(() => {
            liveRefreshTimer = null;
            runLiveRefresh();
        }, 100);
    }

    function prunePresence() {
        const now = Date.now();
        for (const key of Object.keys(presence.value)) {
            const entry = presence.value[key];
            if (!entry || now - (entry.ts || 0) > PRESENCE_TTL_MS) {
                presence.value[key] = undefined;
            }
        }
    }

    // Typed live-event subscriptions: the bus fans out only what this
    // composable asked for, and presence stays TTL-pruned (the sweep timer
    // below only ages out stale entries — all updates are event-driven).
    function handleEditSync(detail) {
        prunePresence();
        const noteID = Number(detail.note_id);
        if (noteID > 0) {
            if (detail.editing) {
                presence.value[String(noteID)] = {
                    editing: true,
                    device_id: detail.device_id || "",
                    ts: Date.now(),
                };
            } else {
                presence.value[String(noteID)] = undefined;
            }
        }
    }

    function handleEditBody(detail) {
        const noteID = Number(detail.note_id);
        if (noteID > 0) {
            const body = typeof detail.body === "string" ? detail.body : "";
            const fromDeviceID = detail.device_id || "";
            applyRemoteBody(noteID, body, fromDeviceID);
            applyRemoteThreadBody(noteID, body, fromDeviceID);
        }
    }

    function handleLiveReady(detail) {
        // synced: the page kept its state and any missed events were
        // replayed into the notes.changed handler — nothing to refetch.
        // !synced (fresh page or resync after an unreplayable gap): the
        // classic full refresh.
        if (detail?.synced) return;
        scheduleLiveRefresh({
            full: true,
            selected: Boolean(selected.value?.id),
            thread: Boolean(threadNote.value?.id),
        });
    }

    function handleNotesChanged(detail) {
        prunePresence();

        if (
            detail.reason === "inline_upload_resolved" &&
            detail.upload_resolution?.note_id
        ) {
            applyInlineUploadResolution(detail.upload_resolution);
            scheduleLiveRefresh({ full: true, selected: false, thread: false });
            return;
        }

        const changedIDs = new Set(
            Array.isArray(detail.note_ids)
                ? detail.note_ids
                      .map((id) => Number(id))
                      .filter((id) => Number.isInteger(id) && id > 0)
                : [],
        );
        const selectedNoteID = selected.value?.id;
        const threadNoteID = threadNote.value?.id;
        scheduleLiveRefresh({
            full: true,
            selected:
                Boolean(selectedNoteID) &&
                (changedIDs.size === 0 || changedIDs.has(selectedNoteID)),
            thread:
                Boolean(threadNoteID) &&
                (changedIDs.size === 0 || changedIDs.has(threadNoteID)),
        });
    }

    watch([dirty, saving], ([isDirty, isSaving]) => {
        if (!liveRefreshPending.value || isDirty || isSaving) {
            return;
        }
        scheduleLiveRefresh({ selected: true });
    });

    watch([threadEditActive, threadSaving], ([editing, savingThread]) => {
        if (!threadRefreshPending.value || editing || savingThread) return;
        threadRefreshPending.value = false;
        scheduleLiveRefresh({ thread: true });
    });

    onMounted(() => {
        offs.push(onEditSync(handleEditSync));
        offs.push(onEditBody(handleEditBody));
        offs.push(onLiveReady(handleLiveReady));
        offs.push(onNotesChanged(handleNotesChanged));
        // Presence TTL sweep: a device that dies mid-edit never sends its
        // edit.sync(false) frame, so stale "editing elsewhere" banners must
        // age out on a timer (pure UI hygiene — no network).
        presenceTimer = window.setInterval(prunePresence, 10000);
    });

    onUnmounted(() => {
        while (offs.length) {
            offs.pop()();
        }
        if (editBodySendTimer) {
            clearTimeout(editBodySendTimer);
            editBodySendTimer = null;
        }
        if (threadEditBodySendTimer) {
            clearTimeout(threadEditBodySendTimer);
            threadEditBodySendTimer = null;
        }
        if (presenceTimer) {
            window.clearInterval(presenceTimer);
            presenceTimer = null;
        }
        if (liveRefreshTimer) {
            window.clearTimeout(liveRefreshTimer);
            liveRefreshTimer = null;
        }
    });

    return {
        editingElsewhere,
        threadEditingElsewhere,
        liveRefreshPending,
        threadRefreshPending,
        scheduleLiveRefresh,
    };
}
