import { jest } from "@jest/globals";
import { ref } from "vue";
import { useNoteEditor } from "../composables/useNoteEditor.js";
import { getNoteType } from "../note-types/registry.js";

const TYPE_OPTIONS = [
    { value: "standard", label: "Standard" },
    { value: "task", label: "Task" },
    { value: "llm_inferencer", label: "LLM Inferencer" },
];

// llm_inferencer is a real singleton type in the registry — reuse it here so
// the singleton filtering path is exercised against real registry metadata.
function setup({ notes = [] } = {}) {
    const notesRef = ref(notes);
    const updateNote = jest.fn().mockResolvedValue({ id: 5, title: "T", tags: [] });
    const createNote = jest.fn().mockResolvedValue({ id: 9, title: "N", tags: [] });
    const loadNotes = jest.fn().mockResolvedValue();
    const refreshHistoryAfterSave = jest.fn().mockResolvedValue();
    const afterSave = jest.fn();
    const hydrateTags = jest.fn();
    const onNoteApplied = jest.fn();
    const editor = useNoteEditor({
        token: ref("tok"),
        typeOptions: TYPE_OPTIONS,
        notes: notesRef,
        updateNote,
        createNote,
        loadNotes,
        refreshHistoryAfterSave,
        afterSave,
        hydrateTags,
        onNoteApplied,
    });
    return {
        editor,
        updateNote,
        createNote,
        loadNotes,
        refreshHistoryAfterSave,
        afterSave,
        hydrateTags,
        onNoteApplied,
    };
}

describe("useNoteEditor", () => {
    it("applySelectedDetail hydrates fields, normalizes tag arrays, and bumps the remount key", () => {
        const { editor, hydrateTags, onNoteApplied } = setup();
        const before = editor.selectedRendererKey.value;
        editor.applySelectedDetail({
            id: 5,
            title: "T",
            body: "B",
            type: "task",
            tags: null,
            auto_tags: null,
            plugin: { config: { a: 1 } },
        });
        expect(editor.selected.value).toMatchObject({
            id: 5,
            title: "T",
            tags: [],
            auto_tags: [],
        });
        expect(editor.editTitle.value).toBe("T");
        expect(editor.editBody.value).toBe("B");
        expect(editor.noteType.value).toBe("task");
        expect(editor.customData.value).toEqual({ a: 1 });
        expect(hydrateTags).toHaveBeenCalled();
        expect(onNoteApplied).toHaveBeenCalled();
        expect(editor.selectedRendererKey.value).toBe(before + 1);
        // remount: false keeps the renderer mounted
        const key = editor.selectedRendererKey.value;
        editor.applySelectedDetail({ id: 5, title: "T2", tags: [] }, { remount: false });
        expect(editor.selectedRendererKey.value).toBe(key);
    });

    it("save() updates an existing note with all fields and runs the afterSave pipeline", async () => {
        const { editor, updateNote, createNote, loadNotes, refreshHistoryAfterSave, afterSave } =
            setup();
        editor.applySelectedDetail({ id: 5, title: "T", body: "B", parent_id: 3, tags: ["x"] });
        editor.dirty.value = true;
        editor.isEditing.value = true;
        await editor.save();

        expect(updateNote).toHaveBeenCalledWith(
            "tok", 5, "T", "B", 3, "standard", null, [],
        );
        expect(refreshHistoryAfterSave).toHaveBeenCalledWith(5);
        expect(loadNotes).toHaveBeenCalled();
        expect(afterSave).toHaveBeenCalled();
        expect(editor.dirty.value).toBe(false);
        expect(editor.isEditing.value).toBe(false);
        expect(createNote).not.toHaveBeenCalled();
    });

    it("save() creates a note when none is selected", async () => {
        const { editor, createNote, updateNote, afterSave } = setup();
        editor.selected.value = { id: null, parent_id: null, title: "" };
        editor.editTitle.value = "New";
        await editor.save();
        expect(createNote).toHaveBeenCalledWith(
            "tok", "New", "", null, "standard", null, [],
        );
        expect(updateNote).not.toHaveBeenCalled();
        expect(afterSave).toHaveBeenCalled();
    });

    it("save() surfaces API errors in saveError and always clears saving", async () => {
        const { editor, updateNote } = setup();
        updateNote.mockRejectedValue(new Error("boom"));
        editor.applySelectedDetail({ id: 5, title: "T", tags: [] });
        editor.dirty.value = true;
        await editor.save();
        expect(editor.saveError.value).toBe("boom");
        expect(editor.saving.value).toBe(false);
        expect(editor.dirty.value).toBe(true);
    });

    it("singleton types disappear from editableTypeOptions once another note holds them", () => {
        // Flip the registry entry's singleton flag for the duration of the
        // test (manifests are normally fetched from the server).
        const entry = getNoteType("llm_inferencer");
        const hadSingleton = entry?.singleton;
        if (entry) entry.singleton = true;
        const { editor } = setup({
            notes: [{ id: 1, type: "llm_inferencer" }],
        });
        editor.applySelectedDetail({ id: 2, title: "Other", type: "task", tags: [] });
        const values = editor.editableTypeOptions.value.map((o) => o.value);
        expect(values).toContain("standard");
        expect(values).toContain("task");
        expect(values).not.toContain("llm_inferencer");

        // the singleton's own note keeps it selectable
        editor.applySelectedDetail({ id: 1, title: "Inf", type: "llm_inferencer", tags: [] });
        const ownValues = editor.editableTypeOptions.value.map((o) => o.value);
        expect(ownValues).toContain("llm_inferencer");

        if (entry) entry.singleton = Boolean(hadSingleton);
    });

    it("confirmLeaveCurrentNote prompts only when there are unsaved changes", () => {
        global.window = { confirm: jest.fn().mockReturnValue(false) };
        const { editor } = setup();
        expect(editor.confirmLeaveCurrentNote()).toBe(true); // clean → no prompt
        expect(global.window.confirm).not.toHaveBeenCalled();

        editor.selected.value = { id: 5 };
        editor.dirty.value = true;
        expect(editor.confirmLeaveCurrentNote()).toBe(false);
        expect(global.window.confirm).toHaveBeenCalledTimes(1);
    });

    it("ensureSelectedNoteSaved saves first and throws if it still has no id", async () => {
        const { editor, createNote } = setup();
        createNote.mockResolvedValue({ id: null, tags: [] }); // save gains no id
        editor.selected.value = { id: null };
        await expect(editor.ensureSelectedNoteSaved()).rejects.toThrow(
            "Save the note before uploading files",
        );
    });
});
