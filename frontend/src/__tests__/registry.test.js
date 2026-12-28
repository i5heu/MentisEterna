import {
    getNoteType,
    getNoteTypeOrDefault,
    getTypeOptions,
    getDefaultChildType,
    isLazyChildren,
    fetchAndMergeManifests,
} from "../note-types/registry.js";
import {
    emptyTableData,
    normalizeTableData,
    serializeTableData,
} from "../note-types/table/tableModel.js";
import { fetchNoteTypes } from "../api.js";

jest.mock("vue", () => ({
    // defineAsyncComponent just wraps its loader; identity is enough for tests.
    defineAsyncComponent: (loader) => loader,
}));

jest.mock("../api.js", () => ({
    fetchNoteTypes: jest.fn(),
}));

describe("note-types registry", () => {
    beforeEach(() => {
        fetchNoteTypes.mockReset();
    });

    test("getNoteType finds a known type and null for unknown", () => {
        const recipe = getNoteType("recipe");
        expect(recipe).not.toBeNull();
        expect(recipe.id).toBe("recipe");
        expect(recipe.label).toBe("Recipe");

        expect(getNoteType("does_not_exist")).toBeNull();
    });

    test("getNoteTypeOrDefault falls back to the first (standard) entry", () => {
        expect(getNoteTypeOrDefault("does_not_exist").id).toBe("standard");
        expect(getNoteTypeOrDefault("task").id).toBe("task");
    });

    test("getTypeOptions returns value+label pairs for every type", () => {
        const options = getTypeOptions();
        expect(options.length).toBeGreaterThan(0);
        for (const opt of options) {
            expect(typeof opt.value).toBe("string");
            expect(typeof opt.label).toBe("string");
        }
        expect(options).toContainEqual({ value: "task", label: "Task" });
    });

    test("getDefaultChildType uses configured default or 'standard'", () => {
        expect(getDefaultChildType("recipe_overview")).toBe("recipe");
        expect(getDefaultChildType("recipe")).toBe("standard");
        expect(getDefaultChildType("missing")).toBe("standard");
    });

    test("isLazyChildren is true only for configured overview types", () => {
        expect(isLazyChildren("recipe_overview")).toBe(true);
        expect(isLazyChildren("recipe")).toBe(false);
        expect(isLazyChildren("missing")).toBe(false);
    });

    test("fetchAndMergeManifests caches manifests and updates labels", async () => {
        fetchNoteTypes.mockResolvedValue([
            { id: "task", label: "Renamed Task" },
        ]);

        await fetchAndMergeManifests("token");
        expect(fetchNoteTypes).toHaveBeenCalledWith("token");

        expect(getNoteType("task").label).toBe("Renamed Task");
    });

    test("fetchAndMergeManifests tolerates fetch failure", async () => {
        fetchNoteTypes.mockRejectedValue(new Error("network down"));
        await expect(fetchAndMergeManifests("token")).resolves.toBeUndefined();
        expect(getNoteType("task")).not.toBeNull();
    });
});

describe("table registry entry", () => {
    const entry = getNoteType("table");

    test("is registered with the expected shape", () => {
        expect(entry).not.toBeNull();
        expect(entry.label).toBe("Table");
        expect(entry.supportsSchemaFallback).toBe(false);
        // vue is mocked: defineAsyncComponent returns the loader itself.
        expect(typeof entry.component).toBe("function");
    });

    test("emptyCustomData returns the starter grid, fresh each call", () => {
        const a = entry.emptyCustomData();
        expect(a).toEqual(emptyTableData());
        const b = entry.emptyCustomData();
        expect(a).not.toBe(b);
        expect(a.columns).not.toBe(b.columns);
    });

    test("normalizeCustomData falls back to the starter grid for invalid input", () => {
        for (const raw of [null, undefined, 42, "x"]) {
            expect(entry.normalizeCustomData(raw, null)).toEqual(
                emptyTableData(),
            );
        }
    });

    test("normalizeCustomData maps a valid object without arrays to an empty grid", () => {
        expect(entry.normalizeCustomData({}, null)).toEqual({
            columns: [],
            rows: [],
        });
    });

    test("normalizeCustomData generates collision-free keys", () => {
        // Regression: positional key generation handed out c2 twice here.
        const out = entry.normalizeCustomData(
            {
                columns: [{ key: "c2", name: "A" }, { name: "B" }],
                rows: [],
            },
            null,
        );
        const keys = out.columns.map((c) => c.key);
        expect(new Set(keys).size).toBe(keys.length);
        expect(keys).toContain("c2");
    });

    test("normalizeCustomData round-trips the component payload", () => {
        const state = normalizeTableData({
            columns: [
                { key: "c1", name: "Item" },
                { key: "c3", name: "Price" },
            ],
            rows: [{ key: "r1", cells: { c1: "Widget", c3: "9.99" } }],
        });
        const restored = entry.normalizeCustomData(
            serializeTableData(state.columns, state.rows),
            null,
        );
        expect(restored).toEqual(state);
    });
});
