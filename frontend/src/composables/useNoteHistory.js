import { ref } from "vue";

// Inline note history (append-only `updates` rows): toggle, lazy fetch on
// first open, and one-click restore of a historic body into the editor.
export function useNoteHistory({ token, selected, editBody, dirty, fetchNoteHistory }) {
    const showHistory = ref(false);
    const history = ref([]);
    const historyLoading = ref(false);

    async function toggleHistory() {
        if (!selected.value?.id) return;
        showHistory.value = !showHistory.value;
        if (showHistory.value && history.value.length === 0) {
            await loadHistory(selected.value.id);
        }
    }

    async function loadHistory(noteId) {
        if (!noteId) return;
        historyLoading.value = true;
        try {
            history.value = await fetchNoteHistory(token.value, noteId);
        } finally {
            historyLoading.value = false;
        }
    }

    function clearHistory() {
        showHistory.value = false;
        history.value = [];
    }

    function restoreBody(body) {
        editBody.value = body;
        dirty.value = true;
    }

    return {
        showHistory,
        history,
        historyLoading,
        toggleHistory,
        loadHistory,
        clearHistory,
        restoreBody,
    };
}
