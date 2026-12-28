/**
 * Pure state logic for the Table note type (spreadsheet-like grid of
 * columns and rows). Extracted from TableNoteType.vue so it can be
 * unit-tested in node (no DOM) — same pattern as gridfinity/dashboard.js.
 *
 * State shape:
 *   columns: [{ key, name }]
 *   rows:    [{ key, cells: { [colKey]: string } }]
 *
 * All update functions are pure: they return new arrays and never mutate
 * their inputs. Keys are unique per collection and stable across
 * save/load cycles — a new key is the lowest unused `<prefix><n>`
 * (c1, c2, … / r1, r2, …), so a key freed by a removal may be reused but
 * never collides with a surviving key (positional/counter-based key
 * generation could duplicate a key after remove → save → reload → add,
 * which would alias two columns onto the same cell storage).
 */

// Server-side caps from pkg/notetype/table/table.go — mirrored here so
// the UI never builds a grid the server would reject on save.
// Keep in sync with maxColumns / maxRows / maxCellLength.
export const MAX_COLUMNS = 50;
export const MAX_ROWS = 500;
export const MAX_CELL_LENGTH = 10000;

/**
 * Lowest unused `<prefix><n>` key not present in `existingKeys`.
 */
export function nextKey(existingKeys, prefix) {
    const used = new Set(existingKeys);
    let n = 1;
    while (used.has(`${prefix}${n}`)) n++;
    return `${prefix}${n}`;
}

/**
 * Starter content for a fresh table note (two named columns, no rows).
 */
export function emptyTableData() {
    return {
        columns: [
            { key: "c1", name: "Column 1" },
            { key: "c2", name: "Column 2" },
        ],
        rows: [],
    };
}

/**
 * Assign keys to normalized entries in two passes: first every valid,
 * non-duplicate existing key is claimed, then missing/duplicate keys are
 * generated against the full claimed set — so a legitimate saved key is
 * never displaced by an earlier keyless entry, and generated keys can
 * never collide with a surviving one.
 */
function assignKeys(entries, prefix) {
    const used = new Set();
    for (const e of entries) {
        if (e.key && !used.has(e.key)) {
            used.add(e.key);
        } else {
            e.key = null;
        }
    }
    for (const e of entries) {
        if (e.key === null) {
            e.key = nextKey(used, prefix);
            used.add(e.key);
        }
    }
}

/**
 * Normalize an arbitrary payload (server config, registry customData) into
 * component state. Missing keys are generated collision-free; duplicate
 * keys in the input are re-keyed (first occurrence keeps its key); invalid
 * cells/name fields fall back to {} / "". Cells are copied, never aliased,
 * and cells referencing unknown columns are preserved (legacy data is
 * never dropped silently).
 */
export function normalizeTableData(raw) {
    if (!raw || typeof raw !== "object") {
        return { columns: [], rows: [] };
    }

    const columns = (Array.isArray(raw.columns) ? raw.columns : []).map(
        (c) => ({
            key: c && c.key ? c.key : null,
            name: c && typeof c.name === "string" ? c.name : "",
        }),
    );
    assignKeys(columns, "c");

    const rows = (Array.isArray(raw.rows) ? raw.rows : []).map((r) => ({
        key: r && r.key ? r.key : null,
        cells:
            r && r.cells && typeof r.cells === "object"
                ? { ...r.cells }
                : {},
    }));
    assignKeys(rows, "r");

    return { columns, rows };
}

/**
 * Serialize component state into the emitted customData payload.
 */
export function serializeTableData(columns, rows) {
    return {
        columns: columns.map((c) => ({ key: c.key, name: c.name })),
        rows: rows.map((r) => ({ key: r.key, cells: { ...r.cells } })),
    };
}

/**
 * Append a column with a unique key and a unique default "Column N" name
 * (the lowest N not already in use — length-based naming duplicates
 * names after a removal). At MAX_COLUMNS the grid is full: no-op.
 */
export function addColumn(columns) {
    if (columns.length >= MAX_COLUMNS) return columns;
    const key = nextKey(
        columns.map((c) => c.key),
        "c",
    );
    const names = new Set(columns.map((c) => c.name));
    let n = 1;
    while (names.has(`Column ${n}`)) n++;
    return [...columns, { key, name: `Column ${n}` }];
}

/**
 * Remove the column at `index` and its cells from every row.
 * Out-of-range index is a no-op.
 */
export function removeColumn(columns, rows, index) {
    const col = columns[index];
    if (!col) return { columns, rows };
    return {
        columns: columns.filter((_, i) => i !== index),
        rows: rows.map((r) => {
            if (!(col.key in r.cells)) return r;
            const cells = { ...r.cells };
            delete cells[col.key];
            return { ...r, cells };
        }),
    };
}

/**
 * Append an empty row with a unique key. At MAX_ROWS the grid is full:
 * no-op.
 */
export function addRow(rows) {
    if (rows.length >= MAX_ROWS) return rows;
    const key = nextKey(
        rows.map((r) => r.key),
        "r",
    );
    return [...rows, { key, cells: {} }];
}

/**
 * Remove the row at `index`. Out-of-range index is a no-op.
 */
export function removeRow(rows, index) {
    if (index < 0 || index >= rows.length) return rows;
    return rows.filter((_, i) => i !== index);
}

/**
 * Set one cell's value. Unknown rowKey leaves the data unchanged.
 */
export function setCellValue(rows, rowKey, colKey, value) {
    return rows.map((r) =>
        r.key === rowKey ? { ...r, cells: { ...r.cells, [colKey]: value } } : r,
    );
}
