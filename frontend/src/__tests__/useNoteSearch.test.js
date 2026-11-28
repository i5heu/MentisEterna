import { jest } from "@jest/globals";
import { computed, ref } from "vue";
import { useNoteSearch } from "../composables/useNoteSearch.js";

const TYPE_OPTIONS = [
    { value: "standard", label: "Standard" },
    { value: "task", label: "Task" },
];

const RESULT = { id: 5, title: "Foo", type: "standard", distance: 0.4 };

function fakeStream(sections) {
    return jest.fn(async (_token, _query, opts) => {
        for (const s of sections) opts.onSection(s);
        opts.onDone({});
    });
}

function setup({ rootNotes = [], streamSearchNotes } = {}) {
    const rootNotesRef = computed(() => rootNotes);
    const searchInputEl = ref(null);
    const noop = () => {};
    const search = useNoteSearch({
        token: ref("tok"),
        streamSearchNotes:
            streamSearchNotes || fakeStream([{ key: "s1", label: "S1", results: [RESULT] }]),
        typeOptions: TYPE_OPTIONS,
        rootNotes: rootNotesRef,
        searchInputEl,
        handleArrowShortcut: noop,
        handleEnterShortcut: noop,
    });
    return { search, searchInputEl };
}

describe("useNoteSearch", () => {
    it("shows root notes when no query is active", () => {
        const { search } = setup({
            rootNotes: [{ id: 1, title: "A", parent_id: null }],
        });
        expect(search.hasSidebarSearch.value).toBe(false);
        expect(search.sidebarList.value).toHaveLength(1);
    });

    it("setSearchTypes never allows an empty type selection", async () => {
        const { search } = setup();
        search.setSearchTypes(["standard", "task"]);
        expect(search.searchSelectedTypes.value).toEqual(
            expect.arrayContaining(["standard", "task"]),
        );
        search.setSearchTypes([]);
        expect(search.searchSelectedTypes.value).toEqual(["standard"]);
    });

    it("toggleSearchType keeps at least one type selected", () => {
        const { search } = setup();
        search.toggleSearchType("standard", false);
        expect(search.searchSelectedTypes.value).toEqual(["standard"]);
    });

    it("doSearch streams sections into flattened results and highlights the first", async () => {
        const { search } = setup();
        search.searchQuery.value = "foo";
        await search.doSearch();
        expect(search.hasSidebarSearch.value).toBe(true);
        expect(search.searchResults.value).toEqual([RESULT]);
        expect(search.searchSectionGroups.value[0].items[0].flatIndex).toBe(0);
        expect(search.highlightedIndex.value).toBe(0);
        expect(search.searching.value).toBe(false);
        expect(search.searchStatusMessage.value).toBe("");
    });

    it("toggleSearchSection collapses a section and flattens it out of the results", async () => {
        const { search } = setup();
        search.searchQuery.value = "foo";
        await search.doSearch();
        search.searchKeyboardMode.value = true;
        search.highlightedIndex.value = 0;
        search.toggleSearchSection("s1");
        expect(search.searchSectionGroups.value[0].collapsed).toBe(true);
        expect(search.searchResults.value).toEqual([]);
        expect(search.highlightedIndex.value).toBe(-1);
    });

    it("clearSearchInput resets all search state", async () => {
        const { search } = setup();
        search.searchQuery.value = "foo";
        await search.doSearch();
        search.clearSearchInput();
        expect(search.searchQuery.value).toBe("");
        expect(search.searchSections.value).toEqual([]);
        expect(search.hasSidebarSearch.value).toBe(false);
        expect(search.highlightedIndex.value).toBe(-1);
        expect(search.searchKeyboardMode.value).toBe(false);
    });

    it("activeSectionKeyForIndex maps a flat index to its section key", async () => {
        const { search } = setup();
        search.searchQuery.value = "foo";
        await search.doSearch();
        expect(search.activeSectionKeyForIndex(0)).toBe("s1");
        expect(search.activeSectionKeyForIndex(99)).toBe("");
    });
});
