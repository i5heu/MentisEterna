import { jest } from "@jest/globals";
import { ref } from "vue";
import { extractID, useNoteUrlSync } from "../composables/useNoteUrlSync.js";

describe("extractID", () => {
    it("parses the leading numeric id from slugs", () => {
        expect(extractID("175:this:is:a:example")).toBe(175);
        expect(extractID("42")).toBe(42);
    });

    it("rejects junk", () => {
        expect(extractID("")).toBeNull();
        expect(extractID(null)).toBeNull();
        expect(extractID("abc:def")).toBeNull();
        expect(extractID("0:foo")).toBeNull();
        expect(extractID("-3:foo")).toBeNull();
    });
});

function setup({ pathname = "/", mobile = false } = {}) {
    global.location = { pathname };
    const pushState = jest.fn();
    const replaceState = jest.fn();
    global.window = { history: { pushState, replaceState } };

    const selected = ref(null);
    const threadNote = ref(null);
    const notes = ref([]);
    const ancestors = ref([{ id: 2, title: "An/ces:tor" }]);
    const threadAncestors = ref([]);
    const fetchNote = jest.fn(async (_t, id) => ({ id, title: `Note ${id}` }));
    const selectNote = jest.fn(async () => true);
    const newNote = jest.fn(() => true);
    const openThreadSidebar = jest.fn(async () => {});
    const closeThreadSidebar = jest.fn();
    const confirmLeaveCurrentNote = jest.fn(() => true);
    const closeLinkHintMode = jest.fn();

    const urlSync = useNoteUrlSync({
        token: ref("tok"),
        notes,
        selected,
        threadNote,
        ancestors,
        threadAncestors,
        isMobile: ref(mobile),
        fetchNote,
        selectNote,
        newNote,
        openThreadSidebar,
        closeThreadSidebar,
        confirmLeaveCurrentNote,
        closeLinkHintMode,
    });
    return {
        urlSync,
        selected,
        threadNote,
        threadAncestors,
        notes,
        pushState,
        replaceState,
        selectNote,
        newNote,
        openThreadSidebar,
        closeThreadSidebar,
        confirmLeaveCurrentNote,
        closeLinkHintMode,
        fetchNote,
    };
}

describe("useNoteUrlSync", () => {
    it("builds /note/<id:slug> URLs from the ancestor chain", () => {
        const { urlSync, selected } = setup();
        selected.value = { id: 5, title: "Leaf" };
        expect(urlSync.buildURL()).toBe("/note/5:An-ces-tor");
    });

    it("builds /note/new for unsaved notes and appends thread slugs", () => {
        const { urlSync, selected, threadNote, threadAncestors } = setup();
        selected.value = { id: null };
        expect(urlSync.buildURL()).toBe("/note/new");

        selected.value = { id: 5 };
        threadNote.value = { id: 9 };
        threadAncestors.value = [{ id: 5, title: "Root" }];
        expect(urlSync.buildURL()).toBe("/note/5:An-ces-tor/thread/9:Root");
    });

    it("pushURL/replaceURL write through window.history", () => {
        const { urlSync, pushState, replaceState } = setup();
        urlSync.pushURL();
        expect(pushState).toHaveBeenCalled();
        urlSync.replaceURL();
        expect(replaceState).toHaveBeenCalled();
    });

    it("loadFromURL clears the selection for non-note paths", async () => {
        const { urlSync, selected, threadNote, closeThreadSidebar, replaceState } = setup({ pathname: "/options" });
        selected.value = { id: 5 };
        threadNote.value = { id: 9 };
        await urlSync.loadFromURL();
        expect(selected.value).toBeNull();
        expect(closeThreadSidebar).toHaveBeenCalledWith({
            updateURL: false,
            skipDirtyCheck: true,
        });
        expect(replaceState).toHaveBeenCalled();
    });

    it("loadFromURL composes a new note for /note/new", async () => {
        const { urlSync, newNote } = setup({ pathname: "/note/new" });
        await urlSync.loadFromURL();
        expect(newNote).toHaveBeenCalledWith(null, {
            skipDirtyCheck: true,
            updateURL: false,
        });
    });

    it("loadFromURL selects the note for /note/<id:slug> and opens threads", async () => {
        const ctx = setup({ pathname: "/note/5:foo/thread/9:bar" });
        await ctx.urlSync.loadFromURL();
        expect(ctx.selectNote).toHaveBeenCalledWith(
            expect.objectContaining({ id: 5 }),
            { skipDirtyCheck: true, updateURL: false },
        );
        expect(ctx.openThreadSidebar).toHaveBeenCalledWith(
            expect.objectContaining({ id: 9 }),
            { updateURL: false, skipDirtyCheck: true },
        );
    });

    it("loadFromURL cancels a pending thread when the URL has no thread part", async () => {
        const { urlSync, threadNote, closeThreadSidebar } = setup({ pathname: "/note/5" });
        expect(threadNote.value).toBeNull();
        await urlSync.loadFromURL();
        expect(closeThreadSidebar).toHaveBeenCalledWith({
            updateURL: false,
            skipDirtyCheck: true,
        });
    });

    it("on mobile, a thread URL opens the thread note as the main view", async () => {
        const ctx = setup({ pathname: "/note/5:foo/thread/9:bar", mobile: true });
        await ctx.urlSync.loadFromURL();
        expect(ctx.selectNote).toHaveBeenCalledWith(
            expect.objectContaining({ id: 9 }),
            { skipDirtyCheck: true, updateURL: false },
        );
        expect(ctx.openThreadSidebar).not.toHaveBeenCalled();
    });

    it("onPopstate re-navigates and closes link hints", async () => {
        const { urlSync, closeLinkHintMode, confirmLeaveCurrentNote } = setup({ pathname: "/note/5" });
        urlSync.onPopstate();
        expect(closeLinkHintMode).toHaveBeenCalled();
        expect(confirmLeaveCurrentNote).toHaveBeenCalled();
    });

    it("onPopstate restores the URL when leaving would lose changes", () => {
        const { urlSync, pushState, confirmLeaveCurrentNote, selectNote } = setup({ pathname: "/note/5" });
        confirmLeaveCurrentNote.mockReturnValue(false);
        urlSync.onPopstate();
        expect(pushState).toHaveBeenCalled();
        expect(selectNote).not.toHaveBeenCalled();
    });
});
