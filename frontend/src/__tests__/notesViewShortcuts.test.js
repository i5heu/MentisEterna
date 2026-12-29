import { ref } from "vue";
import { NOTES_SHORTCUTS } from "../shortcutCatalog.js";
import { createNotesViewShortcutDefinitions } from "../views/notesViewShortcuts.js";

const SIMPLE_HANDLER_BY_SHORTCUT = {
    "show-shortcuts": "toggleHotkeysHelp",
    "show-link-hints": "toggleLinkHintMode",
    "open-options": "openOptions",
    "new-note": "newNote",
    "focus-search": "focusSearchInput",
    "focus-note-title": "focusNoteTitle",
    "focus-note-body": "focusBodyEditor",
    "new-child-note": "newChildNote",
    "attach-file": "onAttachFile",
    "toggle-history": "toggleHistory",
    "delete-note": "confirmDelete",
    "focus-reply-title": "focusReplyTitle",
    "focus-reply-body": "focusReplyBody",
    "send-reply": "sendReply",
    "focus-thread-reply-title": "focusThreadReplyTitle",
    "focus-thread-reply-body": "focusThreadReplyBody",
    "close-thread": "closeThreadSidebar",
    "send-thread-reply": "sendThreadReply",
    "confirm-delete": "doDelete",
    "sidebar-open": "handleEnterShortcut",
    "close-context": "handleEscapeShortcut",
};

function createHarness({ getSaveTarget = null } = {}) {
    const state = {
        selected: ref({ id: 1, parent_id: null }),
        threadNote: ref(null),
        threadEditNoteID: ref(null),
        threadDirty: ref(false),
        threadSaving: ref(false),
        isEditing: ref(false),
        dirty: ref(false),
        saving: ref(false),
        canSendReply: ref(false),
        canSendThreadReply: ref(false),
        showDeleteModal: ref(false),
        deleting: ref(false),
        notes: ref([{ id: 2, title: "Parent" }]),
    };
    const handlerNames = [
        ...Object.values(SIMPLE_HANDLER_BY_SHORTCUT),
        "toggleEdit",
        "save",
        "togglePin",
        "selectNote",
        "handleArrowShortcut",
    ];
    const handlers = Object.fromEntries(
        [...new Set(handlerNames)].map((name) => [name, jest.fn()]),
    );
    const fetchNote = jest.fn();
    const requestAnimationFrameFn = jest.fn((fn) => fn());
    const definitions = createNotesViewShortcutDefinitions({
        state,
        handlers,
        fetchNote,
        token: ref("secret"),
        requestAnimationFrameFn,
        getSaveTarget,
    });
    return { state, handlers, fetchNote, requestAnimationFrameFn, definitions };
}

function definition(h, id) {
    return h.definitions.find((entry) => entry.id === id);
}

describe("createNotesViewShortcutDefinitions", () => {
    it("covers the complete shared shortcut catalog", () => {
        const h = createHarness();
        expect(h.definitions.map((entry) => entry.id)).toEqual(
            NOTES_SHORTCUTS.map((entry) => entry.id),
        );
    });

    it("dispatches simple shortcuts to their injected handlers", () => {
        const h = createHarness();
        for (const [id, handlerName] of Object.entries(SIMPLE_HANDLER_BY_SHORTCUT)) {
            const event = { id };
            definition(h, id).handler(event);
            expect(h.handlers[handlerName]).toHaveBeenCalledTimes(1);
            if (id === "sidebar-open" || id === "close-context") {
                expect(h.handlers[handlerName]).toHaveBeenCalledWith(event);
            }
        }
    });

    it("uses the shared arrow handler for both directions", () => {
        const h = createHarness();
        const up = { key: "ArrowUp" };
        const down = { key: "ArrowDown" };
        definition(h, "sidebar-up").handler(up);
        definition(h, "sidebar-down").handler(down);

        expect(h.handlers.handleArrowShortcut).toHaveBeenNthCalledWith(1, up);
        expect(h.handlers.handleArrowShortcut).toHaveBeenNthCalledWith(2, down);
    });

    it("preserves reactive enabled state", () => {
        const h = createHarness();
        expect(definition(h, "focus-note-title").enabled()).toBe(false);
        h.state.isEditing.value = true;
        expect(definition(h, "focus-note-title").enabled()).toBe(true);

        expect(definition(h, "send-reply").enabled()).toBe(false);
        h.state.canSendReply.value = true;
        expect(definition(h, "send-reply").enabled()).toBe(true);

        expect(definition(h, "show-link-hints").enabled()).toBe(true);
        h.state.selected.value = null;
        expect(definition(h, "show-link-hints").enabled()).toBe(false);
        h.state.threadNote.value = { id: 3 };
        expect(definition(h, "show-link-hints").enabled()).toBe(true);
    });

    it("runs toggle-edit and focuses the body on the next frame", () => {
        const h = createHarness();
        h.state.isEditing.value = false;
        h.handlers.toggleEdit.mockImplementation(() => {
            h.state.isEditing.value = true;
        });
        definition(h, "toggle-edit").handler();

        expect(h.handlers.toggleEdit).toHaveBeenCalledTimes(1);
        expect(h.requestAnimationFrameFn).toHaveBeenCalledTimes(1);
        expect(h.handlers.focusBodyEditor).toHaveBeenCalledTimes(1);
    });

    it("guards save and passes the selected note to toggle-pin", () => {
        const h = createHarness();
        expect(definition(h, "save-note").enabled()).toBe(false);
        h.state.dirty.value = true;
        expect(definition(h, "save-note").enabled()).toBe(true);
        definition(h, "save-note").handler();
        expect(h.handlers.save).toHaveBeenCalledTimes(1);

        h.state.saving.value = true;
        expect(definition(h, "save-note").enabled()).toBe(false);
        definition(h, "toggle-pin").handler();
        expect(h.handlers.togglePin).toHaveBeenCalledWith(h.state.selected.value);
    });

    it("routes save through a dirty inline thread draft", () => {
        const h = createHarness();
        h.state.selected.value = null;
        h.state.threadEditNoteID.value = 3;
        h.state.threadDirty.value = true;
        const save = definition(h, "save-note");

        expect(save.enabled()).toBe(true);
        save.handler();
        expect(h.handlers.save).toHaveBeenCalledTimes(1);

        h.state.threadSaving.value = true;
        expect(save.enabled()).toBe(false);
        save.handler();
        expect(h.handlers.save).toHaveBeenCalledTimes(1);

        h.state.threadSaving.value = false;
        h.state.threadDirty.value = false;
        expect(save.enabled()).toBe(false);
        save.handler();
        expect(h.handlers.save).toHaveBeenCalledTimes(1);
    });

    it("routes save using the focused editor target", () => {
        let target = "main";
        const h = createHarness({ getSaveTarget: () => target });
        h.state.dirty.value = true;
        h.state.threadEditNoteID.value = 3;
        h.state.threadDirty.value = true;
        const save = definition(h, "save-note");

        save.handler();
        expect(h.handlers.save).toHaveBeenLastCalledWith("main");
        target = "thread";
        save.handler();
        expect(h.handlers.save).toHaveBeenLastCalledWith("thread");

        h.state.threadDirty.value = false;
        target = "main";
        expect(save.enabled()).toBe(true);
        save.handler();
        expect(h.handlers.save).toHaveBeenLastCalledWith("main");
        expect(h.handlers.save).toHaveBeenCalledTimes(3);
    });

    it("opens the thread note in the main view", () => {
        const h = createHarness();
        h.state.threadNote.value = { id: 3, title: "Thread" };
        definition(h, "open-thread-main-view").handler();
        expect(h.handlers.selectNote).toHaveBeenCalledWith(h.state.threadNote.value);
    });

    it("finds a parent locally or fetches it by id", async () => {
        const h = createHarness();
        h.state.selected.value.parent_id = 2;
        await definition(h, "open-parent").handler();
        expect(h.fetchNote).not.toHaveBeenCalled();
        expect(h.handlers.selectNote).toHaveBeenCalledWith({ id: 2, title: "Parent" });

        const fetched = { id: 99, title: "Fetched" };
        h.fetchNote.mockResolvedValue(fetched);
        h.state.selected.value.parent_id = 99;
        await definition(h, "open-parent").handler();
        expect(h.fetchNote).toHaveBeenCalledWith("secret", 99);
        expect(h.handlers.selectNote).toHaveBeenCalledWith(fetched);
    });

    it("keeps delete visibility, enabled state, and cancellation behavior", () => {
        const h = createHarness();
        expect(definition(h, "cancel-delete").visible()).toBe(false);
        h.state.showDeleteModal.value = true;
        expect(definition(h, "cancel-delete").visible()).toBe(true);
        expect(definition(h, "cancel-delete").enabled()).toBe(true);

        definition(h, "cancel-delete").handler();
        expect(h.state.showDeleteModal.value).toBe(false);
        h.state.deleting.value = true;
        expect(definition(h, "confirm-delete").enabled()).toBe(false);
    });
});
