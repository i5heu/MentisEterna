import { jest } from "@jest/globals";
import { ref } from "vue";
import { useThreadSidebar } from "../composables/useThreadSidebar.js";

function setup() {
    const fetchNote = jest.fn();
    const fetchChildren = jest.fn().mockResolvedValue([]);
    const fetchAncestors = jest.fn().mockResolvedValue([]);
    const createNote = jest.fn();
    const updateNoteContent = jest.fn(async (_token, id, title, body) => ({
        id,
        title,
        body,
        attachments: [],
    }));
    const loadNotes = jest.fn().mockResolvedValue();
    const afterThreadSave = jest.fn().mockResolvedValue();
    const onCustomDataSync = jest.fn();
    const saveError = ref("");
    const children = ref([]);
    const sidebar = useThreadSidebar({
        token: ref("tok"),
        fetchNote,
        fetchChildren,
        fetchAncestors,
        createNote,
        updateNoteContent,
        loadNotes,
        afterThreadSave,
        onCustomDataSync,
        children,
        saveError,
        selectNote: jest.fn(),
        linkHintActive: () => false,
        hideHints: jest.fn(),
        pushURL: jest.fn(),
    });
    return {
        sidebar,
        fetchNote,
        fetchChildren,
        fetchAncestors,
        updateNoteContent,
        loadNotes,
        afterThreadSave,
        onCustomDataSync,
    };
}

beforeEach(() => {
    global.window = { confirm: jest.fn().mockReturnValue(true) };
});

describe("useThreadSidebar inline editing", () => {
    it("saves only title/body and applies the latest server metadata", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1, type: "task" };
        h.fetchNote.mockResolvedValue({
            id: 1,
            title: "Old title",
            body: "Old body",
            parent_id: null,
            type: "task",
            tags: ["keep"],
            plugin: { config: { private: true } },
        });
        h.fetchAncestors.mockResolvedValue([{ id: 1, title: "New title" }]);
        h.updateNoteContent.mockResolvedValue({
            id: 1,
            title: "New title",
            body: "New body",
            parent_id: 42,
            type: "table",
            tags: ["concurrent"],
            plugin: { config: { private: false } },
            attachments: [],
        });

        expect(await h.sidebar.startThreadEdit({ id: 1 })).toBe(true);
        expect(h.fetchNote).toHaveBeenCalledWith("tok", 1);
        h.sidebar.threadEditTitle.value = "New title";
        h.sidebar.threadEditBody.value = "New body";
        expect(h.sidebar.threadDirty.value).toBe(true);

        expect(await h.sidebar.saveThreadEdit()).toBe(true);
        expect(h.updateNoteContent).toHaveBeenCalledWith(
            "tok",
            1,
            "New title",
            "New body",
        );
        expect(h.sidebar.threadNote.value).toMatchObject({
            id: 1,
            title: "New title",
            parent_id: 42,
            type: "table",
            tags: ["concurrent"],
            plugin: { config: { private: false } },
        });
        expect(h.sidebar.threadAncestors.value).toEqual([{ id: 1, title: "New title" }]);
        expect(h.sidebar.threadEditNoteID.value).toBeNull();
        expect(h.sidebar.threadSaving.value).toBe(false);
        expect(h.loadNotes).toHaveBeenCalled();
        expect(h.afterThreadSave).toHaveBeenCalledWith(
            expect.objectContaining({
                id: 1,
                title: "New title",
                parent_id: 42,
                type: "table",
            }),
        );
    });

    it("updates a child in place and preserves its child_count", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1, type: "standard" };
        h.sidebar.threadChildren.value = [
            { id: 2, title: "Child", body: "Old", child_count: 7 },
        ];
        h.fetchNote.mockResolvedValue({
            id: 2,
            title: "Child",
            body: "Old",
            parent_id: 1,
            type: "standard",
            tags: ["child-tag"],
        });

        await h.sidebar.startThreadEdit({ id: 2 });
        h.sidebar.threadEditBody.value = "Edited child";
        expect(await h.sidebar.saveThreadEdit()).toBe(true);

        expect(h.updateNoteContent).toHaveBeenCalledWith(
            "tok",
            2,
            "Child",
            "Edited child",
        );
        expect(h.sidebar.threadChildren.value[0]).toMatchObject({
            id: 2,
            body: "Edited child",
            child_count: 7,
        });
        expect(h.sidebar.threadNote.value.id).toBe(1);
    });

    it("keeps the draft and surfaces an error when save fails", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockResolvedValue({ id: 1, title: "T", body: "B", tags: [] });
        h.updateNoteContent.mockRejectedValue(new Error("boom"));
        await h.sidebar.startThreadEdit({ id: 1 });
        h.sidebar.threadEditBody.value = "Changed";

        expect(await h.sidebar.saveThreadEdit()).toBe(false);
        expect(h.sidebar.threadSaveError.value).toBe("boom");
        expect(h.sidebar.threadEditNoteID.value).toBe(1);
        expect(h.sidebar.threadEditBody.value).toBe("Changed");
        expect(h.sidebar.threadSaving.value).toBe(false);
        expect(h.afterThreadSave).not.toHaveBeenCalled();
    });

    it("honors discard confirmation when cancelling a dirty draft", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockResolvedValue({ id: 1, title: "T", body: "B", tags: [] });
        await h.sidebar.startThreadEdit({ id: 1 });
        h.sidebar.threadEditBody.value = "Changed";

        global.window.confirm.mockReturnValue(false);
        expect(h.sidebar.cancelThreadEdit()).toBe(false);
        expect(h.sidebar.threadEditNoteID.value).toBe(1);
        global.window.confirm.mockReturnValue(true);
        expect(h.sidebar.cancelThreadEdit()).toBe(true);
        expect(h.sidebar.threadEditNoteID.value).toBeNull();
        expect(h.sidebar.threadEditBody.value).toBe("");
    });

    it("clears the previous draft before hydrating a different note", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockResolvedValue({ id: 1, title: "One", body: "Body 1", tags: [] });
        await h.sidebar.startThreadEdit({ id: 1 });
        h.sidebar.threadEditBody.value = "Dirty draft";

        let resolveSecond;
        h.fetchNote.mockImplementationOnce(
            () => new Promise((resolve) => { resolveSecond = resolve; }),
        );
        const starting = h.sidebar.startThreadEdit({ id: 2 });
        expect(h.sidebar.threadEditNoteID.value).toBeNull();
        expect(h.sidebar.threadEditBody.value).toBe("");

        resolveSecond({ id: 2, title: "Two", body: "Body 2", tags: [] });
        expect(await starting).toBe(true);
        expect(h.sidebar.threadEditNoteID.value).toBe(2);
        expect(h.sidebar.threadEditBody.value).toBe("Body 2");
    });

    it("surfaces a hydration error without activating a draft", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockRejectedValue(new Error("load failed"));

        expect(await h.sidebar.startThreadEdit({ id: 1 })).toBe(false);
        expect(h.sidebar.threadEditNoteID.value).toBeNull();
        expect(h.sidebar.threadSaveError.value).toBe("load failed");
    });

    it("ignores a save response after the visible thread changes", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockResolvedValue({ id: 1, title: "T", body: "B", tags: [] });
        await h.sidebar.startThreadEdit({ id: 1 });
        let resolveUpdate;
        h.updateNoteContent.mockImplementation(
            () => new Promise((resolve) => { resolveUpdate = resolve; }),
        );
        const saving = h.sidebar.saveThreadEdit();
        h.sidebar.threadNote.value = { id: 99, title: "Other thread" };
        resolveUpdate({ id: 1, title: "T", body: "B", tags: [] });

        expect(await saving).toBe(true);
        expect(h.sidebar.threadNote.value.id).toBe(99);
        expect(h.afterThreadSave).not.toHaveBeenCalled();
    });

    it("keeps a dirty draft when thread navigation is declined", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.fetchNote.mockResolvedValue({ id: 1, title: "T", body: "B", tags: [] });
        await h.sidebar.startThreadEdit({ id: 1 });
        h.sidebar.threadEditBody.value = "Dirty draft";
        h.fetchNote.mockClear();
        global.window.confirm.mockReturnValue(false);

        expect(
            await h.sidebar.openThreadSidebar({ id: 2 }, { updateURL: false }),
        ).toBe(false);
        expect(h.fetchNote).not.toHaveBeenCalled();
        expect(h.sidebar.threadNote.value.id).toBe(1);
        expect(h.sidebar.threadEditNoteID.value).toBe(1);
        expect(h.sidebar.threadEditBody.value).toBe("Dirty draft");
    });

    it("does not apply a child reload to a newer thread", async () => {
        const h = setup();
        h.sidebar.threadNote.value = { id: 1 };
        h.sidebar.threadChildren.value = [];
        h.fetchNote.mockResolvedValue({
            id: 2,
            title: "Child",
            body: "B",
            parent_id: 1,
            type: "standard",
            tags: [],
        });
        await h.sidebar.startThreadEdit({ id: 2 });

        let resolveUpdate;
        h.updateNoteContent.mockImplementation(
            () => new Promise((resolve) => { resolveUpdate = resolve; }),
        );
        let resolveChildren;
        let markRequested;
        const requested = new Promise((resolve) => { markRequested = resolve; });
        h.fetchChildren.mockImplementation(() => {
            markRequested();
            return new Promise((resolve) => { resolveChildren = resolve; });
        });

        const saving = h.sidebar.saveThreadEdit();
        resolveUpdate({
            id: 2,
            title: "Child",
            body: "B",
            parent_id: 1,
            type: "standard",
            tags: [],
        });
        await requested;
        h.sidebar.threadNote.value = { id: 99, title: "Other thread" };
        h.sidebar.threadChildren.value = [{ id: 99, title: "Other child" }];
        resolveChildren([{ id: 2, title: "Stale child" }]);

        expect(await saving).toBe(true);
        expect(h.sidebar.threadChildren.value).toEqual([
            { id: 99, title: "Other child" },
        ]);
        expect(h.afterThreadSave).not.toHaveBeenCalled();
    });

    it("ignores an open response after a pending thread is closed", async () => {
        const h = setup();
        let resolveOpen;
        h.fetchNote.mockImplementation(
            () => new Promise((resolve) => { resolveOpen = resolve; }),
        );
        const opening = h.sidebar.openThreadSidebar(
            { id: 1 },
            { updateURL: false },
        );
        expect(h.sidebar.threadNote.value).toBeNull();

        h.sidebar.closeThreadSidebar({
            updateURL: false,
            skipDirtyCheck: true,
        });
        resolveOpen({ id: 1, title: "Stale", body: "", tags: [] });

        expect(await opening).toBe(false);
        expect(h.sidebar.threadNote.value).toBeNull();
    });

    it("ignores an older open response after a newer thread opens", async () => {
        const h = setup();
        let resolveFirst;
        h.fetchNote.mockImplementation((_token, id) => {
            if (id === 1) {
                return new Promise((resolve) => { resolveFirst = resolve; });
            }
            return Promise.resolve({ id, title: `Note ${id}`, body: "", tags: [] });
        });
        const first = h.sidebar.openThreadSidebar({ id: 1 }, { updateURL: false });
        const second = h.sidebar.openThreadSidebar({ id: 2 }, { updateURL: false });
        expect(await second).toBe(true);
        resolveFirst({ id: 1, title: "Stale", body: "", tags: [] });

        expect(await first).toBe(false);
        expect(h.sidebar.threadNote.value.id).toBe(2);
    });

    it("applies persisted note-type sync immutably without dirtying the thread", () => {
        const h = setup();
        const originalConfig = { status: "todo" };
        const original = {
            id: 1,
            type: "task",
            plugin: { config: originalConfig, view: { derived: true } },
            custom_data: originalConfig,
        };
        h.sidebar.threadNote.value = original;
        const before = h.sidebar.threadNote.value;
        const next = { status: "done", completed_at: "server-time" };

        expect(h.sidebar.syncThreadCustomData(1, next)).toBe(true);

        expect(h.sidebar.threadNote.value).not.toBe(before);
        expect(originalConfig).toEqual({ status: "todo" });
        expect(h.sidebar.threadNote.value.plugin.config).toEqual(next);
        expect(h.sidebar.threadNote.value.plugin.view).toEqual({ derived: true });
        expect(h.sidebar.threadNote.value.custom_data).toEqual(next);
        expect(h.onCustomDataSync).toHaveBeenCalledWith(1, next);
        expect(h.sidebar.threadDirty.value).toBe(false);
        expect(h.sidebar.threadSaveError.value).toBe("");
    });

    it("rejects unsupported thread updates visibly instead of dropping them", () => {
        const h = setup();
        const original = {
            id: 1,
            type: "task",
            plugin: { config: { status: "todo" } },
        };
        h.sidebar.threadNote.value = original;
        const beforeKey = h.sidebar.threadRendererKey.value;

        expect(h.sidebar.rejectThreadCustomDataUpdate(1)).toBe(true);

        expect(h.sidebar.threadSaveError.value).toContain("main editor");
        expect(h.sidebar.threadRendererKey.value).toBe(beforeKey + 1);
        expect(h.sidebar.threadNote.value.plugin.config).toEqual({
            status: "todo",
        });
        expect(h.onCustomDataSync).not.toHaveBeenCalled();
        expect(h.sidebar.rejectThreadCustomDataUpdate(99)).toBe(false);
    });

    it("preserves saved subtask ids across thread sync and remount without changing the emit payload", () => {
        const h = setup();
        const originalConfig = {
            status: "in_progress",
            subtasks: [
                { id: 41, label: "one", checked: false },
                { id: 42, label: "two", checked: false },
            ],
        };
        h.sidebar.threadNote.value = {
            id: 1,
            type: "task",
            plugin: { config: originalConfig },
        };
        const emitted = {
            status: "in_progress",
            subtasks: [
                { label: "one", checked: true },
                { label: "two", checked: false },
            ],
        };

        expect(h.sidebar.syncThreadCustomData(1, emitted)).toBe(true);
        const beforeRemountKey = h.sidebar.threadRendererKey.value;
        h.sidebar.threadRendererKey.value += 1;

        expect(h.sidebar.threadRendererKey.value).toBe(beforeRemountKey + 1);
        expect(
            h.sidebar.threadNote.value.plugin.config.subtasks.map((s) => s.id),
        ).toEqual([41, 42]);
        expect(h.sidebar.threadNote.value.plugin.config.subtasks[0].checked).toBe(
            true,
        );
        // The public callback still receives the exact id-less payload; ids
        // are local thread hydration state, not a new persisted field.
        expect(h.onCustomDataSync).toHaveBeenCalledWith(1, emitted);
        expect(emitted.subtasks[0]).not.toHaveProperty("id");
        expect(originalConfig.subtasks[0].checked).toBe(false);
    });
});
