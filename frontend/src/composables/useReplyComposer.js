import { computed, ref } from "vue";
import { getDefaultChildType } from "../note-types/registry.js";

export function hasReplyDraft(title, body) {
    return Boolean(String(title || "").trim() || String(body || "").trim());
}

// Quick-reply composer under the selected note: creates a child note.
export function useReplyComposer({
    token,
    selected,
    dirty,
    save,
    saveError,
    children,
    childrenLoaded,
    loadNotes,
    createNote,
}) {
    const newReplyTitle = ref("");
    const newReplyBody = ref("");
    const sendingReply = ref(false);

    const canSendReply = computed(
        () =>
            Boolean(selected.value?.id) &&
            !sendingReply.value &&
            hasReplyDraft(newReplyTitle.value, newReplyBody.value),
    );

    // Send a reply (creates a new child note under the selected one).
    async function sendReply() {
        if (sendingReply.value) return;
        if (!hasReplyDraft(newReplyTitle.value, newReplyBody.value)) return;
        if (!selected.value?.id) {
            // If the current note is not yet saved, save it first
            if (dirty.value) await save();
            if (!selected.value?.id) return;
        }
        sendingReply.value = true;
        try {
            const childType = getDefaultChildType(selected.value.type);
            const child = await createNote(
                token.value,
                newReplyTitle.value,
                newReplyBody.value,
                selected.value.id,
                childType,
            );
            // Reload the note list so sort order is correct.
            await loadNotes();
            // Mark children as loaded so the reply appears.
            childrenLoaded.value = true;
            // Append to children so it appears in the chat feed
            children.value.push(child);
            newReplyTitle.value = "";
            newReplyBody.value = "";
        } catch (e) {
            saveError.value = e.message;
        } finally {
            sendingReply.value = false;
        }
    }

    return {
        newReplyTitle,
        newReplyBody,
        sendingReply,
        canSendReply,
        sendReply,
    };
}
