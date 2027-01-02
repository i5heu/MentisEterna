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

// The composable claims the device-store fingerprint in edit.sync frames
// (the identity device.hello announces); pin it so same-device frames can
// be told apart from other-device ones.
jest.mock("../device/store.js", () => ({
    getOrCreateDevice: () => Promise.resolve({ id: "my-fingerprint" }),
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
        threadDirty: ref(false),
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

    it("banners only other-device presence, never our own fingerprint", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        await nextTick();
        // same browser profile, other tab: identical fingerprint → no banner
        mockHandlers.editSync({ note_id: 2, editing: true, device_id: "my-fingerprint" });
        expect(h.live.threadEditingElsewhere.value).toBe(false);
        // a different browser profile → banner
        mockHandlers.editSync({ note_id: 2, editing: true, device_id: "other-device" });
        expect(h.live.threadEditingElsewhere.value).toBe(true);
        // our own edit-end frame clears the presence entry
        mockHandlers.editSync({ note_id: 2, editing: false, device_id: "other-device" });
        expect(h.live.threadEditingElsewhere.value).toBe(false);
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

describe("useNotesLiveSync remote-frame data-loss guard", () => {
    it("never overwrites a locally-dirty main-editor draft with a remote frame", async () => {
        const h = setup();
        h.isEditing.value = true;
        h.editBody.value = "my unsaved draft";
        h.dirty.value = true;
        await nextTick();

        mockHandlers.editBody({ note_id: 1, body: "remote typing", device_id: "other-device" });
        expect(h.editBody.value).toBe("my unsaved draft");
        expect(h.dirty.value).toBe(true);
    });

    it("applies remote frames to a clean editor and keeps applying across frames", async () => {
        const h = setup();
        h.isEditing.value = true;
        h.editBody.value = "saved body";
        h.dirty.value = false;
        await nextTick();

        mockHandlers.editBody({ note_id: 1, body: "remote part 1", device_id: "other-device" });
        expect(h.editBody.value).toBe("remote part 1");
        // The first remote frame marked the draft dirty; the second frame
        // must still apply because the content is remote-sourced.
        expect(h.dirty.value).toBe(true);
        mockHandlers.editBody({ note_id: 1, body: "remote part 1 plus", device_id: "other-device" });
        expect(h.editBody.value).toBe("remote part 1 plus");
    });

    it("ignores remote body frames while not editing", async () => {
        const h = setup();
        h.isEditing.value = false;
        h.editBody.value = "viewed body";
        await nextTick();

        mockHandlers.editBody({ note_id: 1, body: "remote typing", device_id: "other-device" });
        expect(h.editBody.value).toBe("viewed body");
        expect(h.dirty.value).toBe(false);
    });

    it("never overwrites a locally-dirty thread draft with a remote frame", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        h.threadEditBody.value = "my thread draft";
        h.threadDirty.value = true;
        await nextTick();

        mockHandlers.editBody({ note_id: 2, body: "remote thread typing", device_id: "other-device" });
        expect(h.threadEditBody.value).toBe("my thread draft");
    });

    it("keeps applying remote thread frames to remote-sourced content", async () => {
        const h = setup();
        h.threadEditNoteID.value = 2;
        h.threadEditBody.value = "";
        h.threadDirty.value = false;
        await nextTick();

        mockHandlers.editBody({ note_id: 2, body: "remote one", device_id: "other-device" });
        expect(h.threadEditBody.value).toBe("remote one");
        h.threadDirty.value = true; // remote content differs from the original
        mockHandlers.editBody({ note_id: 2, body: "remote one two", device_id: "other-device" });
        expect(h.threadEditBody.value).toBe("remote one two");
    });
});
