<template>
    <div class="table-editor">
        <!-- Toolbar -->
        <div v-if="editing" class="table-toolbar">
            <button class="btn-ghost btn-sm" @click="addColumn">
                + Column
            </button>
            <button class="btn-ghost btn-sm" @click="addRow">+ Row</button>
            <span class="table-toolbar-hint">
                {{ localColumns.length }} cols · {{ localRows.length }} rows
            </span>
        </div>

        <!-- Grid -->
        <div v-if="localColumns.length > 0" class="table-grid-wrapper">
            <table class="table-grid">
                <thead>
                    <tr>
                        <th v-if="editing" class="table-row-num-header"></th>
                        <th
                            v-for="(col, colIdx) in localColumns"
                            :key="col.key"
                            class="table-col-header"
                        >
                            <div class="table-col-header-inner">
                                <input
                                    v-if="editing"
                                    v-model="col.name"
                                    class="table-col-name-input"
                                    placeholder="Column name"
                                    @input="emitChange"
                                />
                                <span v-else>{{ col.name || "—" }}</span>
                                <button
                                    v-if="editing && localColumns.length > 1"
                                    class="table-col-remove"
                                    title="Remove column"
                                    @click="removeColumn(colIdx)"
                                >
                                    ×
                                </button>
                            </div>
                        </th>
                        <th v-if="editing" class="table-row-actions-header"></th>
                    </tr>
                </thead>
                <tbody>
                    <tr
                        v-for="(row, rowIdx) in localRows"
                        :key="row.key"
                        class="table-row"
                    >
                        <td v-if="editing" class="table-row-num">
                            {{ rowIdx + 1 }}
                        </td>
                        <td
                            v-for="col in localColumns"
                            :key="col.key"
                            class="table-cell"
                        >
                            <input
                                v-if="editing"
                                :value="row.cells[col.key] || ''"
                                class="table-cell-input"
                                @input="
                                    updateCell(row.key, col.key, $event)
                                "
                            />
                            <span v-else class="table-cell-value">{{
                                row.cells[col.key] || ""
                            }}</span>
                        </td>
                        <td v-if="editing" class="table-row-actions">
                            <button
                                class="table-row-remove"
                                title="Remove row"
                                @click="removeRow(rowIdx)"
                            >
                                ×
                            </button>
                        </td>
                    </tr>
                    <!-- Empty state row -->
                    <tr v-if="localRows.length === 0" class="table-empty-row">
                        <td
                            :colspan="
                                localColumns.length + (editing ? 2 : 0)
                            "
                            class="table-empty-cell"
                        >
                            {{
                                editing
                                    ? 'No rows yet. Click "+ Row" to add one.'
                                    : "No data."
                            }}
                        </td>
                    </tr>
                </tbody>
            </table>
        </div>

        <!-- No columns state -->
        <div v-else class="table-no-columns">
            <p class="empty-hint">
                {{
                    editing
                        ? 'No columns yet. Click "+ Column" to get started.'
                        : "This table is empty."
                }}
            </p>
        </div>
    </div>
</template>

<script setup>
import { ref, watch } from "vue";

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
});

const emit = defineEmits(["selectNote", "update:customData"]);

// Local state
const localColumns = ref([]);
const localRows = ref([]);

// ID counters for generating unique keys
let colCounter = 0;
let rowCounter = 0;

function nextColKey() {
    return `c${++colCounter}`;
}

function nextRowKey() {
    return `r${++rowCounter}`;
}

// Guard to break echo-back loop
let hydrating = false;

function hydrateFromProp() {
    hydrating = true;
    const cd = props.customData;
    if (cd && typeof cd === "object") {
        localColumns.value = Array.isArray(cd.columns)
            ? cd.columns.map((c) => ({
                  key: c.key || nextColKey(),
                  name: c.name || "",
              }))
            : [];
        localRows.value = Array.isArray(cd.rows)
            ? cd.rows.map((r) => ({
                  key: r.key || nextRowKey(),
                  cells:
                      r.cells && typeof r.cells === "object" ? r.cells : {},
              }))
            : [];
    } else {
        localColumns.value = [];
        localRows.value = [];
    }
    // Update counters to avoid key collisions
    colCounter = localColumns.value.length;
    rowCounter = localRows.value.length;
    hydrating = false;
}

// Hydrate when the note identity changes
watch(() => props.note?.id, hydrateFromProp, { immediate: true });

// Also catch async customData arrival
watch(
    () => props.customData,
    (cd) => {
        if (hydrating) return;
        if (!cd || typeof cd !== "object") return;
        // Only hydrate if local state is empty (initial load)
        if (localColumns.value.length === 0 && localRows.value.length === 0) {
            hydrateFromProp();
        }
    },
);

function emitChange() {
    if (hydrating) return;
    emit("update:customData", {
        columns: localColumns.value.map((c) => ({
            key: c.key,
            name: c.name,
        })),
        rows: localRows.value.map((r) => ({
            key: r.key,
            cells: { ...r.cells },
        })),
    });
}

function addColumn() {
    const key = nextColKey();
    localColumns.value.push({
        key,
        name: `Column ${localColumns.value.length + 1}`,
    });
    emitChange();
}

function removeColumn(idx) {
    const col = localColumns.value[idx];
    // Remove the column and its cells from all rows
    localColumns.value.splice(idx, 1);
    for (const row of localRows.value) {
        delete row.cells[col.key];
    }
    emitChange();
}

function addRow() {
    localRows.value.push({
        key: nextRowKey(),
        cells: {},
    });
    emitChange();
}

function removeRow(idx) {
    localRows.value.splice(idx, 1);
    emitChange();
}

function updateCell(rowKey, colKey, event) {
    const row = localRows.value.find((r) => r.key === rowKey);
    if (row) {
        row.cells[colKey] = event.target.value;
        emitChange();
    }
}
</script>

<style scoped>
.table-editor {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
}

.table-toolbar {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.3rem 0;
}

.table-toolbar-hint {
    font-size: 0.75rem;
    color: var(--font-color-secondary);
    margin-left: auto;
}

.table-grid-wrapper {
    overflow-x: auto;
    border: 1px solid var(--border-color);
    border-radius: 4px;
}

.table-grid {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.85rem;
}

.table-col-header {
    background: var(--raised-bg);
    border-bottom: 2px solid var(--border-color);
    padding: 0.3rem 0.5rem;
    text-align: left;
    font-weight: 600;
    color: var(--font-color);
    white-space: nowrap;
}

.table-col-header-inner {
    display: flex;
    align-items: center;
    gap: 0.3rem;
}

.table-col-name-input {
    flex: 1;
    min-width: 4rem;
    padding: 0.2rem 0.3rem;
    font-family: var(--font-mono);
    font-size: 0.8rem;
    font-weight: 600;
    color: var(--font-color);
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    outline: none;
}

.table-col-name-input:focus {
    border-color: var(--accent-teal);
}

.table-col-remove {
    padding: 0 0.3rem;
    font-size: 0.9rem;
    color: var(--font-color-secondary);
    background: transparent;
    border: none;
    border-radius: 2px;
    cursor: pointer;
    line-height: 1;
}

.table-col-remove:hover {
    color: #d9534f;
}

.table-row-num-header,
.table-row-actions-header {
    width: 2rem;
    background: var(--raised-bg);
    border-bottom: 2px solid var(--border-color);
}

.table-row-num {
    width: 2rem;
    padding: 0.3rem 0.4rem;
    text-align: center;
    font-size: 0.75rem;
    color: var(--font-color-secondary);
    background: var(--raised-bg);
    border-bottom: 1px solid var(--border-color);
    border-right: 1px solid var(--border-color);
    user-select: none;
}

.table-cell {
    padding: 0;
    border-bottom: 1px solid var(--border-color);
    border-right: 1px solid var(--border-color);
}

.table-cell:last-child {
    border-right: none;
}

.table-cell-input {
    width: 100%;
    padding: 0.35rem 0.5rem;
    font-family: var(--font-mono);
    font-size: 0.85rem;
    color: var(--font-color);
    background: transparent;
    border: none;
    outline: none;
    box-sizing: border-box;
}

.table-cell-input:focus {
    background: var(--raised-bg);
    box-shadow: inset 0 0 0 1px var(--accent-teal);
}

.table-cell-value {
    display: block;
    padding: 0.35rem 0.5rem;
    min-height: 1.2rem;
    color: var(--font-color);
    white-space: pre-wrap;
    word-break: break-word;
}

.table-row-actions {
    width: 2rem;
    padding: 0.2rem;
    text-align: center;
    border-bottom: 1px solid var(--border-color);
}

.table-row-remove {
    padding: 0 0.35rem;
    font-size: 0.85rem;
    color: var(--font-color-secondary);
    background: transparent;
    border: none;
    border-radius: 2px;
    cursor: pointer;
    line-height: 1;
}

.table-row-remove:hover {
    color: #d9534f;
}

.table-empty-row td {
    padding: 1rem;
    text-align: center;
    color: var(--font-color-secondary);
    font-style: italic;
    font-size: 0.85rem;
}

.table-no-columns {
    padding: 1rem;
    text-align: center;
}

.empty-hint {
    font-size: 0.85rem;
    color: var(--font-color-secondary);
    font-style: italic;
    margin: 0;
}

.table-row:hover .table-cell-value {
    background: var(--raised-bg);
}
</style>
