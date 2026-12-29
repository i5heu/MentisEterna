import { notesShortcutHelpItems } from "../shortcutCatalog.js";

// Static OptionsView shortcut metadata. Live actions and enabled state are
// injected by the view; the help modal combines these with the notes catalog.
export function createOptionsShortcutDefinitions({ actions, handlers }) {
    return [
        {
            id: "show-shortcuts",
            description: "Toggle keyboard shortcuts help",
            hintKey: "K",
            keys: ["Shift+?"],
            allowInInput: true,
            handler: () => handlers.toggleHotkeysHelp(),
        },
        {
            id: "back-to-notes",
            description: "Back to notes",
            hintKey: "H",
            keys: ["Escape", "Mod+,"],
            allowInInput: true,
            handler: () => handlers.goBack(),
        },
        {
            id: "check-printer",
            description: "Check printer connection",
            hintKey: "P",
            allowInInput: true,
            enabled: () => !actions.printerAction.busy,
            handler: () => handlers.checkPrinter(),
        },
        {
            id: "check-ai",
            description: "Test AI connection",
            hintKey: "A",
            allowInInput: true,
            enabled: () => !actions.aiAction.busy,
            handler: () => handlers.checkAI(),
        },
        {
            id: "trigger-backup",
            description: "Create a backup now",
            hintKey: "B",
            allowInInput: true,
            enabled: () => !actions.backupAction.busy,
            handler: () => handlers.triggerBackup(),
        },
        {
            id: "register-passkey",
            description: "Register a passkey",
            hintKey: "R",
            allowInInput: true,
            enabled: () => !actions.passkeyAction.busy,
            handler: () => handlers.registerPasskey(),
        },
        {
            id: "reindex-notes",
            description: "Re-index all notes",
            hintKey: "N",
            allowInInput: true,
            enabled: () => !actions.reindexNotesAction.busy,
            handler: () => handlers.reindexNotes(),
        },
        {
            id: "reindex-ocr",
            description: "Re-index OCR files",
            hintKey: "O",
            allowInInput: true,
            enabled: () => !actions.reindexOCRAction.busy,
            handler: () => handlers.reindexOCR(),
        },
        {
            id: "reindex-stt",
            description: "Re-index STT files",
            hintKey: "T",
            allowInInput: true,
            enabled: () => !actions.reindexSTTAction.busy,
            handler: () => handlers.reindexSTT(),
        },
        {
            id: "refresh-auto-tags",
            description: "Refresh all auto tags",
            hintKey: "U",
            allowInInput: true,
            enabled: () => !actions.autoTagsAction.busy,
            handler: () => handlers.refreshAllAutoTags(),
        },
        {
            id: "recalculate-recipe-categories",
            description: "Recalculate all recipe ingredient categories",
            hintKey: "G",
            allowInInput: true,
            enabled: () => !actions.recipeCategoriesAction.busy,
            handler: () => handlers.recalculateRecipeCategories(),
        },
        {
            id: "delete-unknown-s3",
            description: "Delete unknown S3 files",
            hintKey: "D",
            allowInInput: true,
            enabled: () => !actions.unknownS3Action.busy,
            handler: () => handlers.deleteUnknownS3(),
        },
        {
            id: "delete-search-leftovers",
            description: "Delete orphaned search embeddings and chunks",
            hintKey: "X",
            allowInInput: true,
            enabled: () => !actions.searchLeftoversAction.busy,
            handler: () => handlers.deleteSearchLeftovers(),
        },
        {
            id: "logout",
            description: "Log out",
            hintKey: "L",
            allowInInput: true,
            handler: () => handlers.doLogout(),
        },
    ];
}

export function combineShortcutHelpItems(hotkeys) {
    return [
        ...notesShortcutHelpItems({ excludeIds: ["show-shortcuts"] }),
        ...hotkeys.map((item) => ({
            ...item,
            group: "Options Page",
        })),
    ];
}
