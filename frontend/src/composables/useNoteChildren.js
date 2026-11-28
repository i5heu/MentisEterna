import { ref } from "vue";

// Direct-children feed of the selected note (the chat replies below a note).
export function useNoteChildren({ token, fetchChildren }) {
    const children = ref([]);
    const childrenLoading = ref(false);
    const childrenLoaded = ref(false);

    async function loadChildren(noteId) {
        if (!noteId) {
            children.value = [];
            childrenLoaded.value = false;
            return;
        }
        childrenLoading.value = true;
        try {
            children.value = await fetchChildren(token.value, noteId);
        } catch {
            children.value = [];
        } finally {
            childrenLoading.value = false;
            childrenLoaded.value = true;
        }
    }

    return { children, childrenLoading, childrenLoaded, loadChildren };
}
