import { jest } from "@jest/globals";

const mockHandlers = {};
const mockUnsubscribe = jest.fn();
let mockUnmount = null;

jest.mock("vue", () => {
    const actual = jest.requireActual("vue");
    return {
        ...actual,
        onMounted: (fn) => fn(),
        onUnmounted: (fn) => { mockUnmount = fn; },
    };
});

jest.mock("../liveEvents.js", () => ({
    onEditBody: (fn) => { mockHandlers.editBody = fn; return mockUnsubscribe; },
    onEditSync: (fn) => { mockHandlers.editSync = fn; return mockUnsubscribe; },
    onLiveReady: (fn) => { mockHandlers.liveReady = fn; return mockUnsubscribe; },
    onNotesChanged: (fn) => { mockHandlers.notesChanged = fn; return mockUnsubscribe; },
}));

import { computed, nextTick, ref } from "vue";
import { useNotesLiveSync } from "../composables/useNotesLiveSync.js";

function setup() {
    const selected = ref({ id: 1 });
    const threadNote = ref({ id: 2 });
    const threadEditNoteID = ref(null);
    const refs = {
        selected,
        threadNote,
        threadEditNoteID,
        threadEditBody: ref(""),
        threadEditActive: computed(() => threadEditNoteID.value !== null),
        threadSaving: ref(false),
        isEditing: ref(false),
        editBody: ref(""),
        dirty: ref(false),
        saving: ref(false),
        hasSidebarSearch: ref(false),
        activeUploads: ref([]),
    };
    const fns = {
        sendLiveMessage: jest.fn(),
        loadNotes: jest.fn().mockResolvedValue(),
        refreshSidebarSearch: jest.fn().mockResolvedValue(),
        refreshSelectedCollections: jest.fn().mockResolvedValue(),
        refreshSelectedInPlace: jest.fn().mockResolvedValue(),
        refreshThreadNoteInPlace: jest.fn().mockResolvedValue(),
        applyInlineUploadResolution: jest.fn(),
    };
    const live = useNotesLiveSync({ ...refs, ...fns });
    return { ...refs, ...fns, live };
}

beforeEach(() => {
    jest.useFakeTimers();
    global.window = {
        setTimeout: (...args) => setTimeout(...args),
        clearTimeout: (...args) => clearTimeout(...args),
        setInterval: (...args) => setInterval(...args),
        clearInterval: (...args) => clearInterval(...args),
    };
    for (const key of Object.keys(mockHandlers)) delete mockHandlers[key];
});

afterEach(() => {
    mockUnmount?.();
    mockUnmount = null;
    jest.useRealTimers();
    jest.clearAllMocks();
});

describe("useNotesLiveSync thread inline editing", () => {
    it("defers a thread refresh during editing and flushes it afterwards", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        await nextTick();
        mockHandlers.notesChanged({ reason: "updated", note_ids: [2] });
        await jest.advanceTimersByTimeAsync(100);

        expect(h.refreshThreadNoteInPlace).not.toHaveBeenCalled();
        expect(h.live.threadRefreshPending.value).toBe(true);

        h.threadEditNoteID.value = null;
        await nextTick();
        await jest.advanceTimersByTimeAsync(100);
        expect(h.refreshThreadNoteInPlace).toHaveBeenCalledWith(2);
        expect(h.live.threadRefreshPending.value).toBe(false);
    });

    it("applies remote presence and body frames only to the matching draft", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        h.threadEditBody.value = "local";
        await nextTick();
        mockHandlers.editSync({ note_id: 2, editing: true, device_id: "other-device" });
        expect(h.live.threadEditingElsewhere.value).toBe(true);

        mockHandlers.editBody({ note_id: 2, body: "remote", device_id: "other-device" });
        expect(h.threadEditBody.value).toBe("remote");
        expect(h.editBody.value).toBe("");
        mockHandlers.editBody({ note_id: 99, body: "ignored", device_id: "other-device" });
        expect(h.threadEditBody.value).toBe("remote");
    });

    it("broadcasts draft presence, debounced body frames, and edit end", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        await nextTick();
        expect(h.sendLiveMessage).toHaveBeenCalledWith({
            type: "edit.sync",
            note_id: 2,
            editing: true,
            device_id: expect.any(String),
        });

        h.threadEditBody.value = "typing";
        await nextTick();
        await jest.advanceTimersByTimeAsync(300);
        expect(h.sendLiveMessage).toHaveBeenCalledWith({
            type: "edit.body",
            note_id: 2,
            body: "typing",
        });

        h.threadEditNoteID.value = null;
        await nextTick();
        expect(h.sendLiveMessage).toHaveBeenCalledWith({
            type: "edit.sync",
            note_id: 2,
            editing: false,
            device_id: expect.any(String),
        });
    });

    it("cancels a pending body frame when the draft closes", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        await nextTick();
        h.threadEditBody.value = "typing";
        await nextTick();

        h.threadEditNoteID.value = null;
        await nextTick();
        await jest.advanceTimersByTimeAsync(300);

        expect(h.sendLiveMessage).not.toHaveBeenCalledWith(
            expect.objectContaining({ type: "edit.body" }),
        );
    });
});
