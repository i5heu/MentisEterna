import { ref } from "vue";
import { useNoteRefresh } from "../composables/useNoteRefresh.js";

function createHarness() {
    const refs = {
        token: ref("secret"),
        notes: ref([]),
        loading: ref(false),
        loadError: ref(""),
        ancestors: ref([]),
        threadAncestors: ref([]),
        selected: ref({ id: 1, type: "standard" }),
        threadNote: ref({ id: 2, type: "standard" }),
        threadEditActive: ref(false),
        threadSaveError: ref(""),
        noteType: ref("standard"),
        children: ref([{ id: 3 }]),
        childrenLoaded: ref(false),
        threadChildrenLoaded: ref(false),
        history: ref([{ id: 4 }]),
        showHistory: ref(false),
        activeUploads: ref([]),
    };
    const fns = {
        fetchNotes: jest.fn().mockResolvedValue([{ id: 1 }]),
        fetchNote: jest.fn().mockResolvedValue({ id: 1, type: "standard" }),
        fetchAncestors: jest.fn().mockResolvedValue([{ id: 9 }]),
        populateParentSearch: jest.fn(),
        loadHistory: jest.fn(),
        loadChildren: jest.fn(),
        loadThreadChildren: jest.fn(),
        applySelectedDetail: jest.fn(),
        applyThreadDetail: jest.fn(),
        closeThreadSidebar: jest.fn(),
        pushURL: jest.fn(),
    };
    return {
        ...refs,
        ...fns,
        refresh: useNoteRefresh({ ...refs, ...fns }),
    };
}

describe("useNoteRefresh loading", () => {
    it("loads notes and records failures without staying busy", async () => {
        const h = createHarness();
        await h.refresh.loadNotes();
        expect(h.fetchNotes).toHaveBeenCalledWith("secret");
        expect(h.notes.value).toEqual([{ id: 1 }]);
        expect(h.loading.value).toBe(false);
        expect(h.loadError.value).toBe("");

        h.fetchNotes.mockRejectedValueOnce(new Error("down"));
        await h.refresh.loadNotes();
        expect(h.loadError.value).toBe("down");
        expect(h.loading.value).toBe(false);
    });

    it("loads ancestors and degrades to an empty chain on failure", async () => {
        const h = createHarness();
        await h.refresh.loadAncestors(5);
        expect(h.fetchAncestors).toHaveBeenCalledWith("secret", 5);
        expect(h.ancestors.value).toEqual([{ id: 9 }]);

        h.fetchAncestors.mockRejectedValueOnce(new Error("down"));
        await h.refresh.loadAncestors(6);
        expect(h.ancestors.value).toEqual([]);

        await h.refresh.loadAncestors(null);
        expect(h.ancestors.value).toEqual([]);
    });
});

describe("useNoteRefresh selected note", () => {
    it("refreshes collections and respects lazy children", async () => {
        const h = createHarness();
        h.showHistory.value = true;
        await h.refresh.refreshSelectedCollections(1);

        expect(h.populateParentSearch).toHaveBeenCalledWith(h.selected.value);
        expect(h.loadHistory).toHaveBeenCalledWith(1);
        expect(h.loadChildren).toHaveBeenCalledWith(1);

        h.loadChildren.mockClear();
        h.showHistory.value = false;
        h.selected.value = { id: 1, type: "recipe_overview" };
        h.childrenLoaded.value = false;
        await h.refresh.refreshSelectedCollections(1);
        expect(h.loadChildren).not.toHaveBeenCalled();

        h.childrenLoaded.value = true;
        await h.refresh.refreshSelectedCollections(1);
        expect(h.loadChildren).toHaveBeenCalledWith(1);
    });

    it("skips an in-place refresh while uploads are active", async () => {
        const h = createHarness();
        h.activeUploads.value = [{ id: "upload" }];
        await h.refresh.refreshSelectedInPlace(1);
        expect(h.fetchNote).not.toHaveBeenCalled();
    });

    it("applies a fresh selected note and refreshes its collections", async () => {
        const h = createHarness();
        const full = { id: 1, type: "standard", title: "Full" };
        h.fetchNote.mockResolvedValue(full);
        await h.refresh.refreshSelectedInPlace(1);

        expect(h.fetchNote).toHaveBeenCalledWith("secret", 1);
        expect(h.applySelectedDetail).toHaveBeenCalledWith(full);
        expect(h.populateParentSearch).toHaveBeenCalled();
        expect(h.fetchAncestors).toHaveBeenCalledWith("secret", 1);
        expect(h.loadChildren).toHaveBeenCalledWith(1);
    });

    it("ignores a stale response after the selection changes", async () => {
        const h = createHarness();
        const pending = h.refresh.refreshSelectedInPlace(1);
        h.selected.value = { id: 99, type: "standard" };
        await pending;

        expect(h.applySelectedDetail).not.toHaveBeenCalled();
    });

    it("clears selected state when the note no longer exists", async () => {
        const h = createHarness();
        h.showHistory.value = true;
        h.fetchNote.mockRejectedValue(new Error("not found"));
        await h.refresh.refreshSelectedInPlace(1);

        expect(h.selected.value).toBeNull();
        expect(h.children.value).toEqual([]);
        expect(h.ancestors.value).toEqual([]);
        expect(h.history.value).toEqual([]);
        expect(h.showHistory.value).toBe(false);
        expect(h.pushURL).toHaveBeenCalledTimes(1);
    });
});

describe("useNoteRefresh thread note", () => {
    it("applies the thread detail, children, and ancestors", async () => {
        const h = createHarness();
        const full = { id: 2, type: "standard", title: "Thread" };
        h.fetchNote.mockResolvedValue(full);
        await h.refresh.refreshThreadNoteInPlace(2);

        expect(h.applyThreadDetail).toHaveBeenCalledWith(full);
        expect(h.loadThreadChildren).toHaveBeenCalledTimes(1);
        expect(h.fetchAncestors).toHaveBeenCalledWith("secret", 2);
        expect(h.threadAncestors.value).toEqual([{ id: 9 }]);
    });

    it("closes the thread when its note no longer exists", async () => {
        const h = createHarness();
        h.fetchNote.mockRejectedValue(new Error("not found"));
        await h.refresh.refreshThreadNoteInPlace(2);

        expect(h.closeThreadSidebar).toHaveBeenCalledWith({
            updateURL: false,
            skipDirtyCheck: true,
        });
    });

    it("preserves an active draft when its note is deleted remotely", async () => {
        const h = createHarness();
        h.threadEditActive.value = true;
        h.fetchNote.mockRejectedValue(new Error("not found"));
        await h.refresh.refreshThreadNoteInPlace(2);

        expect(h.closeThreadSidebar).not.toHaveBeenCalled();
        expect(h.threadNote.value.id).toBe(2);
        expect(h.threadSaveError.value).toContain("deleted remotely");
    });
});
