import { jest } from "@jest/globals";
import { computed, ref } from "vue";
import { useSearchListKeyboard } from "../composables/useSearchListKeyboard.js";

// Minimal list-state fixture shared by the three list contexts.
function makeListState({ list = [], query = "" } = {}) {
    return {
        list: ref(list),
        query: ref(query),
        keyboardMode: ref(false),
        highlightedIndex: ref(-1),
    };
}

function setup({
    sidebarList = [],
    sidebarQuery = "",
    parentList = [],
    linkList = [],
} = {}) {
    global.requestAnimationFrame = (cb) => cb();
    global.document = { activeElement: null, querySelector: () => null };

    const sidebar = makeListState({ list: sidebarList, query: sidebarQuery });
    const parent = makeListState({ list: parentList });
    const link = makeListState({ list: linkList });
    const linkSearchIndex = ref(-1);
    const linkSearchVisible = ref(false);
    const linkHintMode = ref(false);
    const showHotkeys = ref(false);
    const showDeleteModal = ref(false);
    const showHistory = ref(false);
    const threadNote = ref(null);
    const threadEditNoteID = ref(null);
    const cancelThreadEdit = jest.fn();
    const hasSidebarSearch = computed(() => Boolean(sidebar.query.value.trim()));

    const selectNote = jest.fn();
    const selectSearchResult = jest.fn(async () => true);
    const selectParent = jest.fn();
    const selectLinkResult = jest.fn();
    const toggleSearchSection = jest.fn();
    const toggleParentSearchSection = jest.fn();
    const toggleLinkSearchSection = jest.fn();
    const clearSearchInput = jest.fn();
    const exitSearchSelectionMode = jest.fn();
    const closeThreadSidebar = jest.fn();
    const closeLinkSearch = jest.fn();
    const closeLinkHintMode = jest.fn();
    const showParentPicker = ref(false);
    const activeSearchSectionKey = ref("");

    const keyboard = useSearchListKeyboard({
        linkHintMode,
        closeLinkHintMode,
        linkSearchVisible,
        closeLinkSearch,
        linkSearchOwnsFocus: () => linkSearchVisible.value,
        linkKeyboardMode: link.keyboardMode,
        linkSelectableEntries: link.list,
        linkSearchResults: link.list,
        linkSearchIndex,
        toggleLinkSearchSection,
        selectLinkResult,
        searchKeyboardMode: sidebar.keyboardMode,
        highlightedIndex: sidebar.highlightedIndex,
        sidebarList: sidebar.list,
        hasSidebarSearch,
        searchQuery: sidebar.query,
        activeSearchSectionKey,
        activeSectionKeyForIndex: () => "s1",
        exitSearchSelectionMode,
        clearSearchInput,
        searchInputEl: ref(null),
        toggleSearchSection,
        parentKeyboardMode: parent.keyboardMode,
        parentSelectableEntries: parent.list,
        parentOptions: parent.list,
        parentHighlightedIndex: parent.highlightedIndex,
        showParentPicker,
        toggleParentSearchSection,
        selectParent,
        showHotkeys,
        showDeleteModal,
        showHistory,
        threadEditNoteID,
        cancelThreadEdit,
        threadNote,
        closeThreadSidebar,
        selectNote,
        selectSearchResult,
    });

    return {
        keyboard,
        sidebar,
        parent,
        link,
        linkSearchIndex,
        linkSearchVisible,
        linkHintMode,
        showHotkeys,
        showDeleteModal,
        showHistory,
        threadNote,
        threadEditNoteID,
        cancelThreadEdit,
        selectNote,
        selectSearchResult,
        selectParent,
        selectLinkResult,
        clearSearchInput,
        exitSearchSelectionMode,
        closeThreadSidebar,
        closeLinkSearch,
        closeLinkHintMode,
    };
}

const down = { key: "ArrowDown", preventDefault: jest.fn() };
const enter = { key: "Enter", preventDefault: jest.fn() };
const esc = { key: "Escape", preventDefault: jest.fn() };

describe("useSearchListKeyboard", () => {
    it("arrows move the highlight through the sidebar list with wrap-around", () => {
        const { keyboard, sidebar, selectNote } = setup({
            sidebarList: [{ id: 1 }, { id: 2 }, { id: 3 }],
        });
        keyboard.handleArrowShortcut({ ...down });
        expect(sidebar.highlightedIndex.value).toBe(0);
        keyboard.handleArrowShortcut({ ...down });
        keyboard.handleArrowShortcut({ ...down });
        expect(sidebar.highlightedIndex.value).toBe(2);
        keyboard.handleArrowShortcut({ ...down }); // wraps to 0
        expect(sidebar.highlightedIndex.value).toBe(0);

        keyboard.handleEnterShortcut({ ...enter });
        expect(selectNote).toHaveBeenCalledWith({ id: 1 });
    });

    it("arrows do nothing for an empty list", () => {
        const { keyboard, sidebar } = setup({ sidebarList: [] });
        const e = { ...down };
        keyboard.handleArrowShortcut(e);
        expect(sidebar.highlightedIndex.value).toBe(-1);
        expect(e.preventDefault).not.toHaveBeenCalled();
    });

    it("search-mode enter delegates to selectSearchResult", async () => {
        const entry = { kind: "result", key: "k", item: { result: { id: 5 } } };
        const ctx = setup({
            sidebarList: [entry],
            sidebarQuery: "foo",
        });
        ctx.sidebar.keyboardMode.value = true;
        ctx.sidebar.highlightedIndex.value = 0;
        ctx.keyboard.handleEnterShortcut({ ...enter });
        await Promise.resolve();
        expect(ctx.selectSearchResult).toHaveBeenCalledWith(
            { id: 5 },
            expect.objectContaining({ highlightIndex: 0 }),
        );
    });

    it("link search owns arrows and enter while its popup is open", () => {
        const result = { id: 5 };
        const ctx = setup({ linkList: [result] });
        ctx.linkSearchVisible.value = true;
        ctx.keyboard.handleArrowShortcut({ ...down });
        expect(ctx.linkSearchIndex.value).toBe(0);
        ctx.keyboard.handleEnterShortcut({ ...enter });
        expect(ctx.selectLinkResult).toHaveBeenCalledWith(result);
        // sidebar navigation untouched
        expect(ctx.sidebar.highlightedIndex.value).toBe(-1);
    });

    it("parent picker arrows move the parent highlight and enter selects", () => {
        const ctx = setup({ parentList: [{ id: 8 }] });
        // pretend the focus is in the parent input
        global.document = {
            activeElement: { classList: { contains: (c) => c === "parent-input" } },
            querySelector: () => null,
        };
        ctx.keyboard.handleArrowShortcut({ ...down });
        expect(ctx.parent.highlightedIndex.value).toBe(0);
        ctx.keyboard.handleEnterShortcut({ ...enter });
        expect(ctx.selectParent).toHaveBeenCalledWith({ id: 8 });
        global.document = { activeElement: null, querySelector: () => null };
    });

    it("escape cancels an inline thread edit before closing the sidebar", () => {
        const ctx = setup();
        ctx.threadNote.value = { id: 9 };
        ctx.threadEditNoteID.value = 9;
        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.cancelThreadEdit).toHaveBeenCalledTimes(1);
        expect(ctx.closeThreadSidebar).not.toHaveBeenCalled();
    });

    it("escape leaves the main editor alone while a thread draft is active", () => {
        const ctx = setup();
        ctx.threadNote.value = { id: 9 };
        ctx.threadEditNoteID.value = 9;
        global.document = {
            activeElement: {
                tagName: "INPUT",
                classList: { contains: () => false },
                closest: (selector) => (selector === ".editor-pane" ? {} : null),
            },
            querySelector: () => null,
        };
        const event = { ...esc, preventDefault: jest.fn() };

        expect(ctx.keyboard.handleEscapeShortcut(event)).toBe(false);
        expect(ctx.cancelThreadEdit).not.toHaveBeenCalled();
        expect(ctx.closeThreadSidebar).not.toHaveBeenCalled();
        expect(event.preventDefault).not.toHaveBeenCalled();
    });

    it("escape still cancels a thread draft from a non-input editor button", () => {
        const ctx = setup();
        ctx.threadNote.value = { id: 9 };
        ctx.threadEditNoteID.value = 9;
        global.document = {
            activeElement: {
                tagName: "BUTTON",
                classList: { contains: () => false },
                closest: (selector) => (selector === ".editor-pane" ? {} : null),
            },
            querySelector: () => null,
        };

        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.cancelThreadEdit).toHaveBeenCalledTimes(1);
    });

    it("escape clears a nonempty search before cancelling a thread draft", () => {
        const ctx = setup({ sidebarQuery: "foo" });
        ctx.threadNote.value = { id: 9 };
        ctx.threadEditNoteID.value = 9;
        global.document = {
            activeElement: {
                classList: { contains: (c) => c === "search-input" },
                closest: () => null,
            },
            querySelector: () => null,
        };

        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.clearSearchInput).toHaveBeenCalledTimes(1);
        expect(ctx.cancelThreadEdit).not.toHaveBeenCalled();
    });

    it("escape closes panels in priority order: thread sidebar before search", () => {
        const ctx = setup({ sidebarQuery: "foo" });
        // focus the sidebar search input (as the real app does when typing)
        global.document = {
            activeElement: {
                classList: { contains: (c) => c === "search-input" },
            },
            querySelector: () => null,
        };
        ctx.threadNote.value = { id: 9 };
        // the real closeThreadSidebar clears the thread note — mirror that
        ctx.closeThreadSidebar.mockImplementation(() => {
            ctx.threadNote.value = null;
        });
        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.closeThreadSidebar).toHaveBeenCalled();
        expect(ctx.clearSearchInput).not.toHaveBeenCalled();

        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.clearSearchInput).toHaveBeenCalled();
        global.document = { activeElement: null, querySelector: () => null };
    });

    it("escape exits keyboard selection mode when the search field has no query", () => {
        const ctx = setup({ sidebarList: [{ id: 1 }] });
        ctx.sidebar.keyboardMode.value = true;
        ctx.sidebar.highlightedIndex.value = 0;
        ctx.keyboard.handleEscapeShortcut({ ...esc });
        expect(ctx.exitSearchSelectionMode).toHaveBeenCalled();
    });

    it("escape closes hint mode, then the link-search popup, before anything else", () => {
        const ctx = setup();
        ctx.linkHintMode.value = true;
        const e1 = { ...esc, preventDefault: jest.fn() };
        ctx.keyboard.handleEscapeShortcut(e1);
        expect(ctx.closeLinkHintMode).toHaveBeenCalledTimes(1);
        expect(e1.preventDefault).toHaveBeenCalled();

        ctx.linkHintMode.value = false; // first escape closed hint mode
        ctx.linkSearchVisible.value = true;
        const e2 = { ...esc, preventDefault: jest.fn() };
        ctx.keyboard.handleEscapeShortcut(e2);
        expect(ctx.closeLinkSearch).toHaveBeenCalledTimes(1);
        expect(e2.preventDefault).toHaveBeenCalled();
        // nothing else was touched by either escape
        expect(ctx.closeThreadSidebar).not.toHaveBeenCalled();
        expect(ctx.clearSearchInput).not.toHaveBeenCalled();
    });
});
