/**
 * Static metadata for the app's global keyboard shortcuts — the single
 * source of truth for the NotesView shortcut definitions (which attach live
 * handlers/enabled closures to each entry) and for the OptionsView
 * "Keyboard Shortcuts" settings button (which renders the help modal).
 *
 * Keep this in sync ONLY with itself: NotesView spreads catalogEntry(id)
 * and adds handler/enabled/visible closures; anything purely descriptive
 * (id, description, keys, hintKey, allowInInput) lives here and nowhere
 * else.
 */

import { formatShortcutCombo } from "./composables/useKeyboardShortcuts.js";

// hint keys the hint-overlay reserves (Ctrl+C / Ctrl+F stay native) — the
// composable drops them; the catalog help items must too.
const RESERVED_HINT_KEYS = new Set(["C", "F"]);

export const NOTES_SHORTCUTS = [
    {
        id: "show-shortcuts",
        description: "Toggle keyboard shortcuts help",
        hintKey: "K",
        keys: ["Shift+?"],
        allowInInput: true,
    },
    {
        id: "show-link-hints",
        description: "Show link hints for visible note links",
        keys: ["Ctrl+L"],
        allowInInput: true,
    },
    {
        id: "open-options",
        description: "Open options",
        hintKey: "O",
        keys: ["Mod+,"],
        allowInInput: true,
    },
    {
        id: "new-note",
        description: "Create a new note",
        hintKey: "N",
        keys: ["Mod+N"],
        allowInInput: true,
    },
    {
        id: "focus-search",
        description: "Focus the search bar",
        hintKey: "/",
        keys: ["Mod+K", "Ctrl+/"],
        allowInInput: true,
    },
    {
        id: "focus-note-title",
        description: "Focus the note title",
        hintKey: "Q",
        keys: [],
    },
    {
        id: "focus-note-body",
        description: "Focus the note body",
        hintKey: "W",
        keys: [],
    },
    {
        id: "toggle-edit",
        description: "Toggle edit / preview",
        hintKey: "E",
        keys: ["Mod+E"],
        allowInInput: true,
    },
    {
        id: "new-child-note",
        description: "Create a child note",
        hintKey: "J",
        keys: [],
        allowInInput: true,
    },
    {
        id: "attach-file",
        description: "Attach a file",
        hintKey: "A",
        keys: [],
        allowInInput: true,
    },
    {
        id: "save-note",
        description: "Save the current note",
        hintKey: "S",
        keys: ["Mod+S"],
        allowInInput: true,
    },
    {
        id: "toggle-history",
        description: "Toggle note history",
        hintKey: "H",
        keys: ["Mod+H"],
        allowInInput: true,
    },
    {
        id: "toggle-pin",
        description: "Pin or unpin the current note",
        hintKey: "P",
        keys: [],
        allowInInput: true,
    },
    {
        id: "delete-note",
        description: "Delete the current note",
        hintKey: "D",
        keys: [],
        allowInInput: true,
    },
    {
        id: "focus-reply-title",
        description: "Focus the reply title",
        hintKey: "I",
        keys: [],
        allowInInput: true,
    },
    {
        id: "focus-reply-body",
        description: "Focus the reply body",
        hintKey: "B",
        keys: [],
        allowInInput: true,
    },
    {
        id: "send-reply",
        description: "Send the reply composer",
        hintKey: "R",
        keys: ["Mod+R"],
        allowInInput: true,
    },
    {
        id: "focus-thread-reply-title",
        description: "Focus the thread reply title",
        hintKey: "G",
        keys: [],
    },
    {
        id: "focus-thread-reply-body",
        description: "Focus the thread reply body",
        hintKey: "V",
        keys: [],
    },
    {
        id: "close-thread",
        description: "Close the thread sidebar",
        hintKey: "X",
        keys: [],
        allowInInput: true,
    },
    {
        id: "open-thread-main-view",
        description: "Open the thread note in the main view",
        hintKey: "U",
        keys: [],
        allowInInput: true,
    },
    {
        id: "send-thread-reply",
        description: "Send the thread reply composer",
        hintKey: "T",
        keys: [],
        allowInInput: true,
    },
    {
        id: "open-parent",
        description: "Open parent note in main view",
        keys: ["u"],
    },
    {
        id: "cancel-delete",
        description: "Cancel delete",
        hintKey: "N",
        keys: ["Escape"],
    },
    {
        id: "confirm-delete",
        description: "Confirm delete",
        hintKey: "Y",
        keys: ["Enter"],
    },
    {
        id: "sidebar-up",
        description: "Move sidebar selection up",
        keys: ["ArrowUp"],
        allowInInput: true,
    },
    {
        id: "sidebar-down",
        description: "Move sidebar selection down",
        keys: ["ArrowDown"],
        allowInInput: true,
    },
    {
        id: "sidebar-open",
        description: "Open the highlighted note or link result",
        keys: ["Enter"],
        allowInInput: true,
    },
    {
        id: "close-context",
        description: "Close the active panel or clear focus",
        keys: ["Escape"],
        allowInInput: true,
    },
];

/**
 * catalogEntry returns a fresh copy of the static metadata for one shortcut
 * id. NotesView spreads it into its live definitions.
 */
export function catalogEntry(id) {
    const entry = NOTES_SHORTCUTS.find((s) => s.id === id);
    if (!entry) {
        throw new Error(`shortcutCatalog: unknown shortcut id ${id}`);
    }
    return { ...entry };
}

/**
 * notesShortcutHelpItems renders the catalog into the help-modal item shape
 * (same formatting as useKeyboardShortcuts' helpItems, minus the live
 * enabled state). Used by the OptionsView settings button so the full
 * notes-view shortcut list is reachable from the options page.
 */
export function notesShortcutHelpItems({
    group = "Notes View",
    excludeIds = [],
} = {}) {
    const excluded = new Set(excludeIds);
    const items = [];
    for (const entry of NOTES_SHORTCUTS) {
        if (excluded.has(entry.id)) continue;
        const badges = [
            entry.hintKey && !RESERVED_HINT_KEYS.has(entry.hintKey)
                ? `Ctrl+${entry.hintKey}`
                : "",
            ...entry.keys.map((combo) => formatShortcutCombo(combo)),
        ].filter(Boolean);
        if (badges.length === 0) continue;
        items.push({
            id: entry.id,
            description: entry.description,
            keys: badges.join(" • "),
            group,
            enabled: true,
        });
    }
    return items;
}
