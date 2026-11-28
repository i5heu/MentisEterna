import { jest } from "@jest/globals";
import { computed, ref } from "vue";
import { useParentSearch } from "../composables/useParentSearch.js";

const SELF = { id: 7, title: "Self", parent_id: null };
const OTHER = { id: 8, title: "Candidate" };

function fakeStream(sections) {
    return jest.fn(async (_token, _query, opts) => {
        for (const s of sections) opts.onSection(s);
        opts.onDone({});
    });
}

function setup({ notes = [SELF], sections = [] } = {}) {
    const notesRef = ref(notes);
    const selected = ref({ ...SELF });
    const dirty = ref(false);
    const ancestors = ref([]);
    const noop = () => {};
    const parent = useParentSearch({
        token: ref("tok"),
        streamSearchNotes: fakeStream(sections),
        selected,
        notes: notesRef,
        dirty,
        ancestors,
        handleArrowShortcut: noop,
        handleEnterShortcut: noop,
    });
    return { parent, selected, dirty, ancestors };
}

describe("useParentSearch", () => {
    it("populateParentSearch prefills the parent title and resets state", () => {
        const notes = [
            SELF,
            { id: 3, title: "Parent Note" },
            OTHER,
        ];
        const selected = ref({ ...SELF, parent_id: 3 });
        const noop = () => {};
        const parent = useParentSearch({
            token: ref("tok"),
            streamSearchNotes: fakeStream([]),
            selected,
            notes: ref(notes),
            dirty: ref(false),
            ancestors: ref([]),
            handleArrowShortcut: noop,
            handleEnterShortcut: noop,
        });
        parent.parentSearchActive.value = true;
        parent.parentHighlightedIndex.value = 2;
        parent.parentSearchSections.value = [{ key: "x" }];

        parent.populateParentSearch(selected.value);
        expect(parent.parentSearch.value).toBe("Parent Note");
        expect(parent.parentSearchSections.value).toEqual([]);
        expect(parent.parentSearchActive.value).toBe(false);
        expect(parent.parentHighlightedIndex.value).toBe(-1);
    });

    it("populateParentSearch clears the input for root notes", () => {
        const { parent } = setup();
        parent.parentSearch.value = "stale";
        parent.populateParentSearch({ parent_id: null });
        expect(parent.parentSearch.value).toBe("");
    });

    it("selectParent assigns parent_id, marks dirty, and pins the picker", () => {
        const { parent, selected, dirty } = setup();
        parent.selectParent(OTHER);
        expect(selected.value.parent_id).toBe(8);
        expect(parent.parentSearch.value).toBe("Candidate");
        expect(parent.showParentPicker.value).toBe(true);
        expect(dirty.value).toBe(true);
    });

    it("clearParent detaches the note, clears ancestors, and marks dirty", () => {
        const { parent, selected, dirty, ancestors } = setup();
        selected.value = { ...SELF, parent_id: 3 };
        ancestors.value = [{ id: 1 }, { id: 3 }];
        parent.clearParent();
        expect(selected.value.parent_id).toBeNull();
        expect(ancestors.value).toEqual([]);
        expect(parent.parentSearch.value).toBe("");
        expect(dirty.value).toBe(true);
    });

    it("resetParentSearch wipes everything including the picker", () => {
        const { parent } = setup();
        parent.parentSearch.value = "x";
        parent.parentSearchSections.value = [{ key: "a" }];
        parent.showParentPicker.value = true;
        parent.resetParentSearch();
        expect(parent.parentSearch.value).toBe("");
        expect(parent.parentSearchSections.value).toEqual([]);
        expect(parent.showParentPicker.value).toBe(false);
    });

    it("doParentSearch streams sections and filters the note itself out", async () => {
        const sections = [
            { key: "s", label: "S", results: [SELF, OTHER] },
        ];
        const { parent } = setup({ sections });
        parent.parentSearch.value = "cand";
        await parent.doParentSearch();
        // SELF was in the stream but is filtered out by the composable
        expect(parent.parentOptions.value).toEqual([OTHER]);
        expect(parent.parentHighlightedIndex.value).toBe(0);
        const resultEntry = parent.parentSelectableEntries.value.find(
            (e) => e.kind === "result",
        );
        expect(resultEntry.item.result).toEqual(OTHER);
    });
});
