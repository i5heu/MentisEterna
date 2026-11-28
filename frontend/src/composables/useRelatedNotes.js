import { ref } from "vue";

// Related notes: semantic neighbors of the selected note (vector search).
// Guarded by a request sequence number so a stale response can never
// overwrite the results of a newer request.
export function useRelatedNotes({ token, fetchRelatedNotes }) {
    const relatedNotes = ref([]);
    let requestSeq = 0;

    async function loadRelated(noteId) {
        if (!noteId) {
            relatedNotes.value = [];
            return;
        }
        const seq = ++requestSeq;
        try {
            const resp = await fetchRelatedNotes(token.value, noteId);
            if (seq !== requestSeq) return; // stale response
            relatedNotes.value =
                resp && Array.isArray(resp.results) ? resp.results : [];
        } catch {
            if (seq === requestSeq) {
                relatedNotes.value = [];
            }
        }
    }

    return { relatedNotes, loadRelated };
}
