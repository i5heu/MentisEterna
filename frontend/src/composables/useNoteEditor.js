import { computed, ref } from "vue";
import { getNoteTypeOrDefault, isSingletonType } from "../note-types/registry.js";

const UNSAVED_NOTE_WARNING =
    "You have unsaved changes in this note. Leave without saving?";

// The note editor core: the selected note, its editable fields (title, body,
// type, customData, tags are hydrated via `hydrateTags`), dirty/saving state,
// save (create or update) + the lightweight placeholder-replace auto-save.
//
// Shell-provided callbacks (all invoked at runtime, so late-bound wrappers are
// fine): `refreshHistoryAfterSave(noteId)`, `loadNotes()`, `afterSave(updated)`
// (parent-search re-population, children/ancestors reload, URL push),
// `hydrateTags(detail)`, `onNoteApplied()` (live-sync pending-flag reset).
export function useNoteEditor({
    token,
    typeOptions,
    notes,
    updateNote,
    updateNoteContent,
    createNote,
    loadNotes,
    refreshHistoryAfterSave,
    afterSave,
    hydrateTags,
    onNoteApplied,
}) {
    const selected = ref(null);
    const editTitle = ref("");
    const editTags = ref([]);
    const editBody = ref("");
    const noteType = ref("standard");
    const customData = ref(null);
    const dirty = ref(false);
    const saving = ref(false);
    const saveError = ref("");
    const isEditing = ref(false);
    const selectedRendererKey = ref(0);
    let savedMetadataSignature = null;

    function metadataSignature() {
        return JSON.stringify({
            parentID: selected.value?.parent_id ?? null,
            type: noteType.value || "standard",
            tags: Array.isArray(editTags.value) ? editTags.value : [],
            customData: customData.value ?? null,
        });
    }

    // Singleton note types (one per app, e.g. llm_inferencer): track which
    // already exist so pickers stop offering them once taken.
    const singletonTypeTaken = computed(() => {
        const taken = new Set();
        for (const n of notes.value) {
            if (n?.type && isSingletonType(n.type)) taken.add(n.type);
        }
        if (selected.value?.type && isSingletonType(selected.value.type)) {
            taken.add(selected.value.type);
        }
        return taken;
    });

    // Options for the edit-mode type select. Singleton types stay listed while
    // they belong to the selected note or while no instance exists yet; once
    // another note holds the type it disappears (the server 400s anyway).
    const editableTypeOptions = computed(() =>
        typeOptions.filter((opt) => {
            if (!isSingletonType(opt.value)) return true;
            if (opt.value === selected.value?.type) return true;
            return !singletonTypeTaken.value.has(opt.value);
        }),
    );

    // Hydrate the editor from a fetched note detail (full plugin data).
    function applySelectedDetail(detail, { remount = true } = {}) {
        if (!detail) return;
        selected.value = {
            ...detail,
            tags: Array.isArray(detail.tags) ? detail.tags : [],
            auto_tags: Array.isArray(detail.auto_tags) ? detail.auto_tags : [],
        };
        editTitle.value = detail.title || "";
        editBody.value = detail.body || "";
        noteType.value = detail.type || "standard";
        customData.value = detail.plugin?.config || detail.custom_data || null;
        hydrateTags(detail);
        savedMetadataSignature = metadataSignature();
        onNoteApplied?.();
        if (remount) {
            selectedRendererKey.value += 1;
        }
    }

    function toggleEdit() {
        isEditing.value = !isEditing.value;
    }

    function onTypeChange() {
        const def = getNoteTypeOrDefault(noteType.value);
        customData.value = def.emptyCustomData();
        // Keep the selected note's type in sync: NoteTypeRenderer resolves
        // the editor component from note.type, so without this the newly
        // picked type's editor only appears after the next save/fetch.
        if (selected.value) {
            selected.value = { ...selected.value, type: noteType.value };
        }
        dirty.value = true;
    }

    function hasUnsavedSelectedChanges() {
        return Boolean(selected.value) && dirty.value;
    }

    function confirmLeaveCurrentNote() {
        if (!hasUnsavedSelectedChanges()) return true;
        return window.confirm(UNSAVED_NOTE_WARNING);
    }

    async function ensureSelectedNoteSaved() {
        if (!selected.value?.id) await save();
        if (!selected.value?.id) {
            throw new Error("Save the note before uploading files");
        }
    }

    async function save() {
        saveError.value = "";
        saving.value = true;
        try {
            let updated;
            if (selected.value.id) {
                updated = await updateNote(
                    token.value,
                    selected.value.id,
                    editTitle.value,
                    editBody.value,
                    selected.value.parent_id,
                    noteType.value,
                    customData.value,
                    editTags.value,
                );
                await refreshHistoryAfterSave(updated.id);
            } else {
                updated = await createNote(
                    token.value,
                    editTitle.value,
                    editBody.value,
                    selected.value.parent_id,
                    noteType.value,
                    customData.value,
                    editTags.value,
                );
            }
            // Reload the full note list so sort order is correct.
            await loadNotes();
            applySelectedDetail(updated);
            dirty.value = false;
            isEditing.value = false;
            afterSave(updated);
        } catch (e) {
            saveError.value = e.message;
        } finally {
            saving.value = false;
        }
    }

    // Silently persists title/body when a placeholder markdown link has been
    // replaced with a real file URL. Unlike save(), this doesn't exit edit
    // mode or reload history. Metadata drafts stay dirty for an explicit save.
    async function saveReplacedPlaceholder() {
        if (!selected.value?.id || saving.value) return;
        const noteID = selected.value.id;
        const title = editTitle.value;
        const body = editBody.value;
        try {
            await updateNoteContent(token.value, noteID, title, body);
            if (selected.value?.id !== noteID || saving.value) return;
            const contentChanged =
                editTitle.value !== title || editBody.value !== body;
            const metadataChanged =
                metadataSignature() !== savedMetadataSignature;
            dirty.value = contentChanged || metadataChanged;
        } catch {
            // Silently ignore — the placeholder will be replaced on next
            // explicit save or the user can save manually.
        }
    }

    return {
        selected,
        editTitle,
        editTags,
        editBody,
        noteType,
        customData,
        dirty,
        saving,
        saveError,
        isEditing,
        selectedRendererKey,
        singletonTypeTaken,
        editableTypeOptions,
        applySelectedDetail,
        toggleEdit,
        onTypeChange,
        hasUnsavedSelectedChanges,
        confirmLeaveCurrentNote,
        ensureSelectedNoteSaved,
        save,
        saveReplacedPlaceholder,
    };
}
