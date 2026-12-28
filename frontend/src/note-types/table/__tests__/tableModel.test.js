/**
 * Tests for the Table note type's pure state logic: normalization of
 * server/registry payloads, serialization, and the column/row/cell update
 * functions — including key uniqueness across remove → save → reload → add
 * cycles (positional key generation used to alias columns onto shared cell
 * storage after a reload).
 */
import {
    nextKey,
    emptyTableData,
    normalizeTableData,
    serializeTableData,
    addColumn,
    removeColumn,
    addRow,
    removeRow,
    setCellValue,
    MAX_COLUMNS,
    MAX_ROWS,
    MAX_CELL_LENGTH,
} from "../tableModel.js";

describe("nextKey", () => {
    test("returns the lowest unused key", () => {
        expect(nextKey([], "c")).toBe("c1");
        expect(nextKey(["c1"], "c")).toBe("c2");
        expect(nextKey(["c1", "c2", "c3"], "c")).toBe("c4");
    });

    test("reuses a gap left by a removal", () => {
        expect(nextKey(["c1", "c3"], "c")).toBe("c2");
    });

    test("ignores keys with other prefixes", () => {
        expect(nextKey(["r1", "r2"], "c")).toBe("c1");
    });
});

describe("emptyTableData", () => {
    test("returns two named starter columns and no rows", () => {
        expect(emptyTableData()).toEqual({
            columns: [
                { key: "c1", name: "Column 1" },
                { key: "c2", name: "Column 2" },
            ],
            rows: [],
        });
    });

    test("returns a fresh object each call", () => {
        const a = emptyTableData();
        const b = emptyTableData();
        expect(a).not.toBe(b);
        expect(a.columns).not.toBe(b.columns);
    });
});

describe("normalizeTableData", () => {
    test("invalid input normalizes to empty state", () => {
        for (const raw of [null, undefined, 42, "x", []]) {
            expect(normalizeTableData(raw)).toEqual({
                columns: [],
                rows: [],
            });
        }
    });

    test("missing columns/rows arrays normalize to empty", () => {
        expect(normalizeTableData({})).toEqual({ columns: [], rows: [] });
        expect(normalizeTableData({ columns: "nope", rows: 7 })).toEqual({
            columns: [],
            rows: [],
        });
    });

    test("preserves existing keys, names, and cells", () => {
        const raw = {
            columns: [
                { key: "c1", name: "Name" },
                { key: "c7", name: "Price" },
            ],
            rows: [{ key: "r3", cells: { c1: "Widget", c7: "9.99" } }],
        };
        expect(normalizeTableData(raw)).toEqual({
            columns: [
                { key: "c1", name: "Name" },
                { key: "c7", name: "Price" },
            ],
            rows: [{ key: "r3", cells: { c1: "Widget", c7: "9.99" } }],
        });
    });

    test("generates keys for keyless columns and rows", () => {
        const { columns, rows } = normalizeTableData({
            columns: [{ name: "A" }, { name: "B" }],
            rows: [{ cells: {} }, { cells: {} }],
        });
        expect(columns.map((c) => c.key)).toEqual(["c1", "c2"]);
        expect(rows.map((r) => r.key)).toEqual(["r1", "r2"]);
    });

    test("generated keys never collide with surviving keys", () => {
        // The remove → save → reload scenario: surviving keys are c2/c3,
        // positional generation would hand the next column c2 or c3 again.
        const { columns } = normalizeTableData({
            columns: [{ key: "c2", name: "A" }, { key: "c3", name: "B" }, {}],
        });
        const keys = columns.map((c) => c.key);
        expect(new Set(keys).size).toBe(keys.length);
        expect(keys).toContain("c2");
        expect(keys).toContain("c3");
    });

    test("duplicate keys in the input are re-keyed", () => {
        const { columns, rows } = normalizeTableData({
            columns: [{ key: "c1" }, { key: "c1" }],
            rows: [{ key: "r1" }, { key: "r1" }],
        });
        expect(columns.map((c) => c.key)).toEqual(["c1", "c2"]);
        expect(rows.map((r) => r.key)).toEqual(["r1", "r2"]);
    });

    test("invalid names and cells fall back to defaults", () => {
        const { columns, rows } = normalizeTableData({
            columns: [{ key: "c1", name: 42 }, { key: "c2" }],
            rows: [{ key: "r1", cells: "nope" }, { key: "r2", cells: null }],
        });
        expect(columns.map((c) => c.name)).toEqual(["", ""]);
        expect(rows.map((r) => r.cells)).toEqual([{}, {}]);
    });

    test("copies cells instead of aliasing the input", () => {
        const raw = {
            columns: [{ key: "c1", name: "A" }],
            rows: [{ key: "r1", cells: { c1: "x" } }],
        };
        const { rows } = normalizeTableData(raw);
        rows[0].cells.c1 = "changed";
        expect(raw.rows[0].cells.c1).toBe("x");
    });
});

describe("serializeTableData", () => {
    test("produces the customData payload shape", () => {
        const payload = serializeTableData(
            [
                { key: "c1", name: "Name" },
                { key: "c2", name: "Price" },
            ],
            [{ key: "r1", cells: { c1: "Widget", c2: "9.99" } }],
        );
        expect(payload).toEqual({
            columns: [
                { key: "c1", name: "Name" },
                { key: "c2", name: "Price" },
            ],
            rows: [{ key: "r1", cells: { c1: "Widget", c2: "9.99" } }],
        });
    });

    test("deep-copies cells so later edits do not mutate the payload", () => {
        const rows = [{ key: "r1", cells: { c1: "x" } }];
        const payload = serializeTableData([{ key: "c1", name: "A" }], rows);
        rows[0].cells.c1 = "y";
        expect(payload.rows[0].cells.c1).toBe("x");
    });

    test("round-trips through normalizeTableData", () => {
        const state = {
            columns: [
                { key: "c1", name: "Name" },
                { key: "c4", name: "Price" },
            ],
            rows: [
                { key: "r1", cells: { c1: "Widget", c4: "9.99" } },
                { key: "r2", cells: { c1: "Gadget" } },
            ],
        };
        const restored = normalizeTableData(
            serializeTableData(state.columns, state.rows),
        );
        expect(restored).toEqual(state);
    });
});

describe("addColumn", () => {
    test("appends a column with default name and unique key", () => {
        const cols = addColumn([
            { key: "c1", name: "Column 1" },
            { key: "c2", name: "Column 2" },
        ]);
        expect(cols).toHaveLength(3);
        expect(cols[2]).toEqual({ key: "c3", name: "Column 3" });
    });

    test("never reuses a surviving key after a removal + reload", () => {
        // Simulate: c1..c3 exist, c1 was removed, state saved and reloaded
        // (normalize preserves c2/c3), then a new column is added.
        const reloaded = normalizeTableData({
            columns: [
                { key: "c2", name: "Column 2" },
                { key: "c3", name: "Column 3" },
            ],
            rows: [],
        }).columns;
        const cols = addColumn(reloaded);
        const keys = cols.map((c) => c.key);
        expect(new Set(keys).size).toBe(keys.length);
        expect(keys.sort()).toEqual(["c1", "c2", "c3"]);
    });

    test("does not mutate the input array", () => {
        const input = [{ key: "c1", name: "A" }];
        addColumn(input);
        expect(input).toHaveLength(1);
    });
});

describe("removeColumn", () => {
    const columns = [
        { key: "c1", name: "Name" },
        { key: "c2", name: "Price" },
    ];
    const rows = [
        { key: "r1", cells: { c1: "Widget", c2: "9.99" } },
        { key: "r2", cells: { c1: "Gadget", c2: "19.99" } },
    ];

    test("removes the column and its cells from every row", () => {
        const next = removeColumn(columns, rows, 1);
        expect(next.columns).toEqual([{ key: "c1", name: "Name" }]);
        expect(next.rows).toEqual([
            { key: "r1", cells: { c1: "Widget" } },
            { key: "r2", cells: { c1: "Gadget" } },
        ]);
    });

    test("leaves rows without that cell untouched", () => {
        const sparseRows = [
            { key: "r1", cells: { c1: "Widget" } },
            { key: "r2", cells: { c2: "9.99" } },
        ];
        const next = removeColumn(columns, sparseRows, 0);
        expect(next.rows[0].cells).toEqual({});
        expect(next.rows[1]).toBe(sparseRows[1]);
    });

    test("out-of-range index is a no-op", () => {
        const next = removeColumn(columns, rows, 5);
        expect(next.columns).toBe(columns);
        expect(next.rows).toBe(rows);
    });

    test("does not mutate the inputs", () => {
        removeColumn(columns, rows, 0);
        expect(columns).toHaveLength(2);
        expect(rows[0].cells).toEqual({ c1: "Widget", c2: "9.99" });
    });
});

describe("addRow / removeRow", () => {
    test("addRow appends an empty row with a unique key", () => {
        const rows = addRow(addRow([]));
        expect(rows).toEqual([
            { key: "r1", cells: {} },
            { key: "r2", cells: {} },
        ]);
    });

    test("addRow does not collide with surviving keys", () => {
        const rows = addRow([{ key: "r1", cells: {} }, { key: "r3", cells: {} }]);
        expect(rows.map((r) => r.key)).toEqual(["r1", "r3", "r2"]);
    });

    test("removeRow removes by index", () => {
        const rows = [
            { key: "r1", cells: {} },
            { key: "r2", cells: {} },
            { key: "r3", cells: {} },
        ];
        expect(removeRow(rows, 1).map((r) => r.key)).toEqual(["r1", "r3"]);
    });

    test("removeRow out-of-range is a no-op", () => {
        const rows = [{ key: "r1", cells: {} }];
        expect(removeRow(rows, 3)).toBe(rows);
        expect(removeRow(rows, -1)).toBe(rows);
    });
});

describe("setCellValue", () => {
    test("sets the value on the matching row", () => {
        const rows = [
            { key: "r1", cells: { c1: "a" } },
            { key: "r2", cells: { c1: "b" } },
        ];
        const next = setCellValue(rows, "r2", "c1", "updated");
        expect(next[0].cells.c1).toBe("a");
        expect(next[1].cells.c1).toBe("updated");
    });

    test("adds a cell for a column that has no value yet", () => {
        const next = setCellValue([{ key: "r1", cells: {} }], "r1", "c2", "x");
        expect(next[0].cells).toEqual({ c2: "x" });
    });

    test("unknown rowKey leaves the data unchanged", () => {
        const rows = [{ key: "r1", cells: { c1: "a" } }];
        expect(setCellValue(rows, "nope", "c1", "x")).toEqual(rows);
    });

    test("does not mutate the input rows", () => {
        const rows = [{ key: "r1", cells: { c1: "a" } }];
        setCellValue(rows, "r1", "c1", "b");
        expect(rows[0].cells.c1).toBe("a");
    });
});

describe("editing session end-to-end (model level)", () => {
    test("add → fill → remove → reload keeps keys unique and data intact", () => {
        // Fresh note from the registry's emptyCustomData.
        let { columns, rows } = normalizeTableData(emptyTableData());

        // User adds a column and two rows, fills some cells.
        columns = addColumn(columns);
        rows = addRow(addRow(rows));
        rows = setCellValue(rows, rows[0].key, "c1", "Widget");
        rows = setCellValue(rows, rows[1].key, "c3", "42");

        // Save + reload (serialize → normalize), then remove the middle
        // column and add a new one — keys must stay unique throughout.
        const saved = serializeTableData(columns, rows);
        ({ columns, rows } = normalizeTableData(saved));
        ({ columns, rows } = removeColumn(columns, rows, 1));
        columns = addColumn(columns);

        const colKeys = columns.map((c) => c.key);
        expect(new Set(colKeys).size).toBe(colKeys.length);
        // The removed column's cells are gone, the others survived.
        expect(rows[0].cells).toEqual({ c1: "Widget" });
        expect(rows[1].cells).toEqual({ c3: "42" });
        // Every remaining cell key belongs to an existing column.
        for (const row of rows) {
            for (const cellKey of Object.keys(row.cells)) {
                expect(colKeys).toContain(cellKey);
            }
        }
    });
});

describe("nextKey edge cases", () => {
    test("ignores keys that merely share the prefix", () => {
        expect(nextKey(["c", "cx", "c1x", "rc1", "C1"], "c")).toBe("c1");
    });

    test("treats keys as opaque strings (c01 is not c1)", () => {
        expect(nextKey(["c01"], "c")).toBe("c1");
    });

    test("handles large key spaces", () => {
        const existing = Array.from({ length: 50 }, (_, i) => `c${i + 1}`);
        expect(nextKey(existing, "c")).toBe("c51");
    });
});

describe("normalizeTableData robustness", () => {
    test("is idempotent", () => {
        const raw = {
            columns: [{ key: "c2", name: "A" }, {}, { key: "c2", name: "dup" }],
            rows: [{ cells: { c2: "x" } }, { key: "r1", cells: null }],
        };
        const once = normalizeTableData(raw);
        expect(normalizeTableData(once)).toEqual(once);
    });

    test("junk entries in the columns/rows arrays do not throw", () => {
        const { columns, rows } = normalizeTableData({
            columns: [null, 42, "x", {}, { key: "c1", name: "A" }],
            rows: [null, 7, "y", {}],
        });
        expect(columns).toHaveLength(5);
        expect(rows).toHaveLength(4);
        const colKeys = columns.map((c) => c.key);
        expect(new Set(colKeys).size).toBe(colKeys.length);
        for (const c of columns) {
            expect(typeof c.key).toBe("string");
            expect(typeof c.name).toBe("string");
        }
        for (const r of rows) {
            expect(typeof r.key).toBe("string");
            expect(typeof r.cells).toBe("object");
        }
    });

    test("legitimate keys win over earlier keyless entries", () => {
        const { columns } = normalizeTableData({
            columns: [{}, { key: "c1", name: "A" }, {}],
        });
        expect(columns.map((c) => c.key)).toEqual(["c2", "c1", "c3"]);
        expect(columns[1].name).toBe("A");
    });

    test("empty-string keys are treated as missing", () => {
        const { columns, rows } = normalizeTableData({
            columns: [{ key: "", name: "A" }],
            rows: [{ key: "", cells: {} }],
        });
        expect(columns[0].key).toBe("c1");
        expect(rows[0].key).toBe("r1");
    });

    test("cells referencing unknown columns are preserved (legacy data)", () => {
        const raw = {
            columns: [{ key: "c1", name: "A" }],
            rows: [{ key: "r1", cells: { c1: "a", c9: "legacy" } }],
        };
        const { columns, rows } = normalizeTableData(raw);
        const restored = normalizeTableData(serializeTableData(columns, rows));
        expect(restored.rows[0].cells).toEqual({ c1: "a", c9: "legacy" });
    });

    test("non-string cell values survive a save/load round-trip", () => {
        const { columns, rows } = normalizeTableData({
            columns: [{ key: "c1", name: "A" }],
            rows: [{ key: "r1", cells: { c1: 42 } }],
        });
        const restored = normalizeTableData(serializeTableData(columns, rows));
        expect(restored.rows[0].cells.c1).toBe(42);
    });

    test("large grids normalize with all keys unique", () => {
        const raw = {
            columns: Array.from({ length: 100 }, () => ({})),
            rows: Array.from({ length: 200 }, () => ({ cells: {} })),
        };
        const { columns, rows } = normalizeTableData(raw);
        const colKeys = columns.map((c) => c.key);
        const rowKeys = rows.map((r) => r.key);
        expect(new Set(colKeys).size).toBe(100);
        expect(new Set(rowKeys).size).toBe(200);
    });
});

describe("serializeTableData edge cases", () => {
    test("empty state serializes to an empty payload", () => {
        expect(serializeTableData([], [])).toEqual({ columns: [], rows: [] });
    });

    test("strips fields outside the payload contract", () => {
        const payload = serializeTableData(
            [{ key: "c1", name: "A", internal: true }],
            [{ key: "r1", cells: { c1: "x" }, extra: "drop" }],
        );
        expect(payload.columns[0]).toEqual({ key: "c1", name: "A" });
        expect(payload.rows[0]).toEqual({ key: "r1", cells: { c1: "x" } });
    });
});

describe("update function edge cases", () => {
    test("addColumn into an empty list starts at c1 / Column 1", () => {
        expect(addColumn([])).toEqual([{ key: "c1", name: "Column 1" }]);
    });

    test("removeColumn at index 0 and at the last index", () => {
        const cols = [
            { key: "c1", name: "A" },
            { key: "c2", name: "B" },
            { key: "c3", name: "C" },
        ];
        const rows = [{ key: "r1", cells: { c1: "1", c2: "2", c3: "3" } }];
        const first = removeColumn(cols, rows, 0);
        expect(first.columns.map((c) => c.key)).toEqual(["c2", "c3"]);
        expect(first.rows[0].cells).toEqual({ c2: "2", c3: "3" });
        const last = removeColumn(cols, rows, 2);
        expect(last.columns.map((c) => c.key)).toEqual(["c1", "c2"]);
        expect(last.rows[0].cells).toEqual({ c1: "1", c2: "2" });
    });

    test("removeColumn with a negative index is a no-op", () => {
        const cols = [{ key: "c1", name: "A" }];
        const next = removeColumn(cols, [], -1);
        expect(next.columns).toBe(cols);
    });

    test("removing the only column empties its cells but keeps the rows", () => {
        const next = removeColumn(
            [{ key: "c1", name: "A" }],
            [{ key: "r1", cells: { c1: "x" } }],
            0,
        );
        expect(next.columns).toEqual([]);
        expect(next.rows).toEqual([{ key: "r1", cells: {} }]);
    });

    test("addRow into an empty list starts at r1", () => {
        expect(addRow([])).toEqual([{ key: "r1", cells: {} }]);
    });

    test("removeRow removes the first and the last row", () => {
        const rows = [
            { key: "r1", cells: {} },
            { key: "r2", cells: {} },
            { key: "r3", cells: {} },
        ];
        expect(removeRow(rows, 0).map((r) => r.key)).toEqual(["r2", "r3"]);
        expect(removeRow(rows, 2).map((r) => r.key)).toEqual(["r1", "r2"]);
    });

    test("setCellValue overwrites, clears, and preserves unicode/newlines", () => {
        let rows = [{ key: "r1", cells: { c1: "a" } }];
        rows = setCellValue(rows, "r1", "c1", "b");
        expect(rows[0].cells.c1).toBe("b");
        rows = setCellValue(rows, "r1", "c1", "");
        expect(rows[0].cells.c1).toBe("");
        rows = setCellValue(rows, "r1", "c1", "héllo\nwörld");
        expect(rows[0].cells.c1).toBe("héllo\nwörld");
    });

    test("setCellValue keeps untouched row identity (structural sharing)", () => {
        const rows = [
            { key: "r1", cells: { c1: "a" } },
            { key: "r2", cells: { c1: "b" } },
        ];
        const next = setCellValue(rows, "r2", "c1", "z");
        expect(next).not.toBe(rows);
        expect(next[0]).toBe(rows[0]);
        expect(next[1]).not.toBe(rows[1]);
    });
});

describe("deterministic fuzz: invariants across random edit sessions", () => {
    // mulberry32 — seeded PRNG so any failure is exactly reproducible.
    function mulberry32(seed) {
        return function () {
            seed |= 0;
            seed = (seed + 0x6d2b79f5) | 0;
            let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
            t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
            return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
        };
    }

    test("300 random operations keep keys unique, cells consistent, round-trips lossless", () => {
        const rand = mulberry32(20260214);
        const pick = (n) => Math.floor(rand() * n);
        let { columns, rows } = normalizeTableData(emptyTableData());

        const checkInvariants = () => {
            const colKeys = columns.map((c) => c.key);
            const rowKeys = rows.map((r) => r.key);
            expect(new Set(colKeys).size).toBe(colKeys.length);
            expect(new Set(rowKeys).size).toBe(rowKeys.length);
            for (const row of rows) {
                for (const cellKey of Object.keys(row.cells)) {
                    expect(colKeys).toContain(cellKey);
                }
            }
            // A save/load cycle never loses or alters data.
            const restored = normalizeTableData(
                serializeTableData(columns, rows),
            );
            expect(restored).toEqual({ columns, rows });
        };

        for (let i = 0; i < 300; i++) {
            const op = pick(6);
            if (op === 0) {
                columns = addColumn(columns);
            } else if (op === 1 && columns.length > 0) {
                ({ columns, rows } = removeColumn(
                    columns,
                    rows,
                    pick(columns.length),
                ));
            } else if (op === 2) {
                rows = addRow(rows);
            } else if (op === 3 && rows.length > 0) {
                rows = removeRow(rows, pick(rows.length));
            } else if (op === 4 && columns.length > 0 && rows.length > 0) {
                const row = rows[pick(rows.length)];
                const col = columns[pick(columns.length)];
                rows = setCellValue(rows, row.key, col.key, `v${i}`);
            } else {
                // Simulate save + reload.
                ({ columns, rows } = normalizeTableData(
                    serializeTableData(columns, rows),
                ));
            }
            checkInvariants();
        }
    });

    test("a second seed exercises different operation orderings", () => {
        const rand = mulberry32(42);
        const pick = (n) => Math.floor(rand() * n);
        let { columns, rows } = normalizeTableData(emptyTableData());
        for (let i = 0; i < 300; i++) {
            const op = pick(5);
            if (op === 0) {
                columns = addColumn(columns);
            } else if (op === 1 && columns.length > 1) {
                // Never remove the last column here — the component hides
                // the remove button when only one column remains.
                ({ columns, rows } = removeColumn(
                    columns,
                    rows,
                    pick(columns.length),
                ));
            } else if (op === 2) {
                rows = addRow(rows);
            } else if (op === 3 && rows.length > 0) {
                rows = removeRow(rows, pick(rows.length));
            } else if (columns.length > 0 && rows.length > 0) {
                const row = rows[pick(rows.length)];
                const col = columns[pick(columns.length)];
                rows = setCellValue(rows, row.key, col.key, `w${i}`);
            }
            const colKeys = columns.map((c) => c.key);
            expect(new Set(colKeys).size).toBe(colKeys.length);
            expect(new Set(rows.map((r) => r.key)).size).toBe(rows.length);
        }
    });
});

describe("server caps (mirrored from pkg/notetype/table/table.go)", () => {
    test("cap constants match the server", () => {
        expect(MAX_COLUMNS).toBe(50);
        expect(MAX_ROWS).toBe(500);
        expect(MAX_CELL_LENGTH).toBe(10000);
    });

    test("addColumn is a no-op at the column cap", () => {
        let cols = [];
        for (let i = 0; i < MAX_COLUMNS; i++) cols = addColumn(cols);
        expect(cols).toHaveLength(MAX_COLUMNS);
        // Same reference back: the grid is full, nothing was appended.
        expect(addColumn(cols)).toBe(cols);
    });

    test("addRow is a no-op at the row cap", () => {
        let rows = [];
        for (let i = 0; i < MAX_ROWS; i++) rows = addRow(rows);
        expect(rows).toHaveLength(MAX_ROWS);
        expect(addRow(rows)).toBe(rows);
    });

    test("caps do not interfere with removal at the limit", () => {
        let cols = [];
        for (let i = 0; i < MAX_COLUMNS; i++) cols = addColumn(cols);
        const { columns } = removeColumn(cols, [], 0);
        expect(columns).toHaveLength(MAX_COLUMNS - 1);
        // A slot freed by removal can be filled again.
        expect(addColumn(columns)).toHaveLength(MAX_COLUMNS);
    });
});

describe("default column names stay unique", () => {
    test("lowest unused name after a removal (no duplicate Column 3)", () => {
        const cols = [
            { key: "c1", name: "Column 1" },
            { key: "c3", name: "Column 3" },
        ];
        const next = addColumn(cols);
        expect(next.map((c) => c.name)).toEqual([
            "Column 1",
            "Column 3",
            "Column 2",
        ]);
    });

    test("skips names already in use", () => {
        const cols = [
            { key: "c1", name: "Column 1" },
            { key: "c2", name: "Column 2" },
            { key: "c3", name: "Column 4" },
        ];
        expect(addColumn(cols)[3].name).toBe("Column 3");
    });

    test("custom names do not block the defaults", () => {
        const cols = [{ key: "c1", name: "Item" }];
        expect(addColumn(cols)[1].name).toBe("Column 1");
    });

    test("names stay unique across repeated remove/add cycles", () => {
        let cols = emptyTableData().columns;
        for (let i = 0; i < 20; i++) {
            cols = addColumn(cols);
            if (cols.length > 2) {
                cols = removeColumn(cols, [], 1).columns;
            }
            const names = cols.map((c) => c.name);
            expect(new Set(names).size).toBe(names.length);
        }
    });
});
