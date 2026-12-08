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
    const presence = ref({});
    const editingElsewhere = computed(() => {
        const id = selected.value?.id;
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

    watch([isEditing, () => selected.value?.id], ([editing, noteID]) => {
        if (!noteID) return;
        sendLiveMessage({
            type: "edit.sync",
            note_id: Number(noteID),
            editing: Boolean(editing),
            device_id: deviceId,
        });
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

    function applyRemoteBody(noteID, body, fromDeviceID) {
        const target = selected.value;
        if (!target || target.id !== noteID || fromDeviceID === deviceId) return;
        if (editBody.value === body) return;
        lastEditBodySent[String(noteID)] = body;
        editBody.value = body;
        dirty.value = true;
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
                await refreshThreadNoteInPlace(threadNote.value.id);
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
            applyRemoteBody(
                noteID,
                typeof detail.body === "string" ? detail.body : "",
                detail.device_id || "",
            );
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
        liveRefreshPending,
        scheduleLiveRefresh,
    };
}
