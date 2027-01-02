<template>
    <div ref="rootEl" class="note-type-picker">
        <input
            ref="inputEl"
            v-model="displayText"
            class="note-type-input"
            type="text"
            role="combobox"
            aria-haspopup="listbox"
            :aria-expanded="open"
            :aria-controls="listboxId"
            :aria-activedescendant="activeDescendant"
            :aria-label="label"
            :placeholder="placeholder"
            :data-value="modelValue"
            autocomplete="off"
            spellcheck="false"
            @focus="onFocus"
            @click="onClick"
            @input="onInput"
            @keydown="onKeydown"
            @blur="closeDropdown()"
        />
        <div
            v-if="open"
            :id="listboxId"
            class="note-type-dropdown"
            role="listbox"
            :aria-label="label"
        >
            <div
                v-for="(opt, i) in filteredOptions"
                :id="optionId(i)"
                :key="opt.value"
                class="note-type-option"
                :class="{
                    highlighted: i === highlight,
                    selected: opt.value === modelValue,
                }"
                role="option"
                :aria-selected="opt.value === modelValue"
                :data-value="opt.value"
                @mousedown.prevent
                @click="pick(opt)"
                @mouseenter="highlight = i"
            >
                {{ opt.label }}
            </div>
            <div
                v-if="filteredOptions.length === 0"
                class="note-type-empty"
            >
                No matching note types
            </div>
        </div>
    </div>
</template>

<script setup>
// Searchable single-select for note types — replaces the native <select> in
// the note editor (create + edit mode). The input shows the current type's
// label; focusing opens the option list with the text selected so typing
// replaces it and filters the list. Arrow keys move the highlight, Enter
// picks, Escape/blur/outside-click close and restore the current label.
//
// `change` is emitted right after `update:modelValue` (and only when the
// value actually changed, like a native select), so parents reading the model
// in their change handler already see the new value. The filtering, ranking,
// and highlight math live in noteTypePicker.js (unit-tested); this component
// is the thin Vue wiring. `data-value` on the input and the options exposes
// the current/available type ids to the E2E harness.
import {
    computed,
    nextTick,
    onBeforeUnmount,
    ref,
    useId,
    watch,
} from "vue";
import {
    filterTypeOptions,
    moveHighlight,
    selectedIndex,
} from "./noteTypePicker.js";

const props = defineProps({
    modelValue: { type: String, default: "" },
    options: { type: Array, default: () => [] },
    label: { type: String, default: "Note type" },
    placeholder: { type: String, default: "Filter note types…" },
});
const emit = defineEmits(["update:modelValue", "change"]);

const rootEl = ref(null);
const inputEl = ref(null);
const open = ref(false);
const displayText = ref("");
const filterText = ref("");
const highlight = ref(-1);

const uid = useId();
const listboxId = `note-type-listbox-${uid}`;
const optionId = (i) => `note-type-option-${uid}-${i}`;

const selectedLabel = computed(() => {
    const found = props.options.find((o) => o.value === props.modelValue);
    return found ? found.label : props.modelValue;
});
const filteredOptions = computed(() =>
    filterTypeOptions(props.options, filterText.value),
);
const activeDescendant = computed(() =>
    open.value &&
    highlight.value >= 0 &&
    highlight.value < filteredOptions.value.length
        ? optionId(highlight.value)
        : undefined,
);

// Keep the closed input in sync with external model/option changes (note
// selection, singleton filtering, manifest relabels).
watch(
    [() => props.modelValue, selectedLabel],
    () => {
        if (!open.value) displayText.value = selectedLabel.value;
    },
    { immediate: true },
);

// Close on outside mousedown while open (option clicks use
// @mousedown.prevent, so they never reach this as "outside").
function onDocumentMousedown(event) {
    if (rootEl.value && !rootEl.value.contains(event.target)) {
        closeDropdown();
    }
}
watch(open, (isOpen) => {
    if (isOpen) {
        document.addEventListener("mousedown", onDocumentMousedown);
    } else {
        document.removeEventListener("mousedown", onDocumentMousedown);
    }
});
onBeforeUnmount(() =>
    document.removeEventListener("mousedown", onDocumentMousedown),
);

function openDropdown() {
    if (open.value) return;
    open.value = true;
    filterText.value = "";
    const idx = selectedIndex(filteredOptions.value, props.modelValue);
    highlight.value =
        idx >= 0 ? idx : filteredOptions.value.length > 0 ? 0 : -1;
}

function closeDropdown({ restore = true } = {}) {
    if (!open.value) return;
    open.value = false;
    highlight.value = -1;
    filterText.value = "";
    if (restore) displayText.value = selectedLabel.value;
}

function onFocus() {
    openDropdown();
    // Select the current label so typing replaces it instead of appending.
    // For mouse focus the following mouseup collapses the selection again —
    // onClick re-applies it (click fires after mouseup).
    nextTick(() => inputEl.value?.select());
}

function onClick() {
    if (open.value) inputEl.value?.select();
}

function onInput(event) {
    if (!open.value) open.value = true;
    filterText.value = event.target.value;
    highlight.value = filteredOptions.value.length > 0 ? 0 : -1;
}

function scrollHighlightIntoView() {
    nextTick(() => {
        rootEl.value
            ?.querySelector(".note-type-option.highlighted")
            ?.scrollIntoView({ block: "nearest" });
    });
}

function onKeydown(event) {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        event.stopPropagation();
        if (!open.value) {
            openDropdown();
            return;
        }
        highlight.value = moveHighlight(
            highlight.value,
            event.key === "ArrowDown" ? 1 : -1,
            filteredOptions.value.length,
        );
        scrollHighlightIntoView();
    } else if (event.key === "Enter") {
        event.preventDefault();
        event.stopPropagation();
        if (!open.value) {
            openDropdown();
            return;
        }
        const opt = filteredOptions.value[highlight.value];
        if (opt) pick(opt);
    } else if (event.key === "Escape") {
        // The app's capture-phase global shortcut handler blurs any focused
        // input on Escape (useKeyboardShortcuts.onKeyDown) — like every other
        // input in the app — which closes the dropdown via @blur and restores
        // the label. This branch is the fallback for when that handler is
        // suspended (e.g. a modal is open): close and restore without letting
        // the key reach other handlers. When the dropdown is already closed
        // the key belongs to the global shortcuts, as in any other input.
        if (!open.value) return;
        event.preventDefault();
        event.stopPropagation();
        closeDropdown();
    } else if (event.key === "Tab") {
        closeDropdown();
    }
}

function pick(opt) {
    closeDropdown({ restore: false });
    displayText.value = opt.label;
    if (opt.value !== props.modelValue) {
        emit("update:modelValue", opt.value);
        emit("change", opt.value);
    }
    // Keep the label selected so immediate typing filters again.
    nextTick(() => inputEl.value?.select());
}
</script>

<style scoped>
.note-type-picker {
    position: relative;
    flex: 0 1 240px;
    min-width: 140px;
}

.note-type-input {
    width: 100%;
    box-sizing: border-box;
    background: var(--raised-bg);
    color: var(--font-color);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.35rem 0.5rem;
    font-size: 0.85rem;
    font-family: inherit;
    outline: none;
    cursor: text;
}

.note-type-input:focus {
    border-color: var(--accent-teal);
}

.note-type-dropdown {
    position: absolute;
    top: 100%;
    left: 0;
    right: 0;
    margin-top: 2px;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    max-height: 220px;
    overflow-y: auto;
    z-index: 50;
    box-shadow: 0 4px 12px var(--shadow-color);
}

.note-type-option {
    padding: 0.35rem 0.6rem;
    font-size: 0.82rem;
    cursor: pointer;
    color: var(--font-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    transition: background 0.1s;
}

.note-type-option:hover {
    background: var(--panel-bg);
}

.note-type-option.highlighted {
    background: rgba(255, 179, 71, 0.1);
    box-shadow: inset 3px 0 0 var(--tag-bg-color);
}

.note-type-option.selected {
    color: var(--accent-teal);
    font-weight: 700;
}

.note-type-empty {
    padding: 0.5rem 0.6rem;
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    text-align: center;
}
</style>
