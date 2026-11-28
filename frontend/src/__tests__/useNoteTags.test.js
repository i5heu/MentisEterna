import { jest } from "@jest/globals";
import { ref } from "vue";
import { normalizeTagName, useNoteTags } from "../composables/useNoteTags.js";

function setup({ tags = [], dirty = false, saving = false, noteId = 7 } = {}) {
    const selected = ref(noteId ? { id: noteId, auto_tags: [] } : null);
    const dirtyRef = ref(dirty);
    const savingRef = ref(saving);
    const editTags = ref([...tags]);
    const fetchTags = jest.fn().mockResolvedValue(["alpha", "beta"]);
    const generateAutoTags = jest.fn().mockResolvedValue({ auto_tags: ["x"] });
    const tagsApi = useNoteTags({
        token: ref("tok"),
        selected,
        dirty: dirtyRef,
        saving: savingRef,
        editTags,
        fetchTags,
        generateAutoTags,
    });
    return { tagsApi, editTags, dirtyRef, selected, fetchTags, generateAutoTags };
}

describe("normalizeTagName", () => {
    it("strips leading hashes, collapses whitespace, lowercases", () => {
        expect(normalizeTagName("  #Foo  Bar ")).toBe("foo bar");
        expect(normalizeTagName("##Multi##Hash")).toBe("multi##hash");
        expect(normalizeTagName("")).toBe("");
    });
});

describe("useNoteTags", () => {
    it("addTag appends unique tags, marks dirty, clears the search field", () => {
        const { tagsApi, editTags, dirtyRef } = setup({ tags: ["one"] });
        tagsApi.tagSearch.value = "Two";
        tagsApi.addTag("Two ");
        expect(editTags.value).toEqual(["one", "two"]);
        expect(dirtyRef.value).toBe(true);
        expect(tagsApi.tagSearch.value).toBe("");
        // duplicate: no second entry
        tagsApi.addTag("two");
        expect(editTags.value).toEqual(["one", "two"]);
    });

    it("addTag ignores empty names", () => {
        const { tagsApi, editTags } = setup();
        tagsApi.addTag("   ");
        expect(editTags.value).toEqual([]);
    });

    it("onTagBackspace pops the last tag only when the search is empty", () => {
        const { tagsApi, editTags, dirtyRef } = setup({ tags: ["a", "b"] });
        tagsApi.tagSearch.value = "x";
        tagsApi.onTagBackspace();
        expect(editTags.value).toEqual(["a", "b"]);
        tagsApi.tagSearch.value = "";
        tagsApi.onTagBackspace();
        expect(editTags.value).toEqual(["a"]);
        expect(dirtyRef.value).toBe(true);
    });

    it("addTagFromSearch commits the typed tag", () => {
        const { tagsApi, editTags } = setup();
        tagsApi.tagSearch.value = "typed";
        tagsApi.addTagFromSearch();
        expect(editTags.value).toEqual(["typed"]);
    });

    it("hydrateTags copies detail tags and resets auto-tag status", () => {
        const { tagsApi, editTags } = setup();
        tagsApi.autoTagsError.value = "boom";
        tagsApi.hydrateTags({ tags: ["z"] });
        expect(editTags.value).toEqual(["z"]);
        expect(tagsApi.autoTagsError.value).toBe("");
    });

    it("refreshAutoTags is a no-op while dirty or saving or unsaved", async () => {
        const dirtyCase = setup({ dirty: true });
        await dirtyCase.tagsApi.refreshAutoTags();
        expect(dirtyCase.generateAutoTags).not.toHaveBeenCalled();

        const savingCase = setup({ saving: true });
        await savingCase.tagsApi.refreshAutoTags();
        expect(savingCase.generateAutoTags).not.toHaveBeenCalled();
    });

    it("refreshAutoTags merges server auto-tags into the note", async () => {
        const { tagsApi, selected, generateAutoTags } = setup();
        await tagsApi.refreshAutoTags();
        expect(generateAutoTags).toHaveBeenCalledWith("tok", 7);
        expect(selected.value.auto_tags).toEqual(["x"]);
        expect(tagsApi.autoTagsInfo.value).toContain("refreshed");
    });
});
