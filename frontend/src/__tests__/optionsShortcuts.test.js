import {
    combineShortcutHelpItems,
    createOptionsShortcutDefinitions,
} from "../views/optionsShortcuts.js";

const ACTION_BY_SHORTCUT = {
    "check-printer": "printerAction",
    "check-ai": "aiAction",
    "trigger-backup": "backupAction",
    "register-passkey": "passkeyAction",
    "reindex-notes": "reindexNotesAction",
    "reindex-ocr": "reindexOCRAction",
    "reindex-stt": "reindexSTTAction",
    "refresh-auto-tags": "autoTagsAction",
    "recalculate-recipe-categories": "recipeCategoriesAction",
    "delete-unknown-s3": "unknownS3Action",
    "delete-search-leftovers": "searchLeftoversAction",
};

const HANDLER_BY_SHORTCUT = {
    "show-shortcuts": "toggleHotkeysHelp",
    "back-to-notes": "goBack",
    "check-printer": "checkPrinter",
    "check-ai": "checkAI",
    "trigger-backup": "triggerBackup",
    "register-passkey": "registerPasskey",
    "reindex-notes": "reindexNotes",
    "reindex-ocr": "reindexOCR",
    "reindex-stt": "reindexSTT",
    "refresh-auto-tags": "refreshAllAutoTags",
    "recalculate-recipe-categories": "recalculateRecipeCategories",
    "delete-unknown-s3": "deleteUnknownS3",
    "delete-search-leftovers": "deleteSearchLeftovers",
    logout: "doLogout",
};

function createHarness() {
    const actions = Object.fromEntries(
        Object.values(ACTION_BY_SHORTCUT).map((name) => [name, { busy: false }]),
    );
    const handlers = Object.fromEntries(
        Object.values(HANDLER_BY_SHORTCUT).map((name) => [name, jest.fn()]),
    );
    return {
        actions,
        handlers,
        definitions: createOptionsShortcutDefinitions({ actions, handlers }),
    };
}

describe("createOptionsShortcutDefinitions", () => {
    it("keeps the complete options shortcut catalog and key metadata", () => {
        const { definitions } = createHarness();
        expect(definitions.map((definition) => definition.id)).toEqual([
            "show-shortcuts",
            "back-to-notes",
            "check-printer",
            "check-ai",
            "trigger-backup",
            "register-passkey",
            "reindex-notes",
            "reindex-ocr",
            "reindex-stt",
            "refresh-auto-tags",
            "recalculate-recipe-categories",
            "delete-unknown-s3",
            "delete-search-leftovers",
            "logout",
        ]);
        expect(definitions[0]).toMatchObject({
            id: "show-shortcuts",
            hintKey: "K",
            keys: ["Shift+?"],
            allowInInput: true,
        });
        expect(definitions[1]).toMatchObject({
            id: "back-to-notes",
            hintKey: "H",
            keys: ["Escape", "Mod+,"],
            allowInInput: true,
        });
    });

    it("dispatches every shortcut to its injected handler", () => {
        const h = createHarness();
        for (const [id, handlerName] of Object.entries(HANDLER_BY_SHORTCUT)) {
            const definition = h.definitions.find((entry) => entry.id === id);
            definition.handler();
            expect(h.handlers[handlerName]).toHaveBeenCalledTimes(1);
        }
    });

    it("reads each enabled state from the owning admin action", () => {
        const h = createHarness();
        for (const [id, actionName] of Object.entries(ACTION_BY_SHORTCUT)) {
            const definition = h.definitions.find((entry) => entry.id === id);
            h.actions[actionName].busy = true;
            expect(definition.enabled()).toBe(false);
            h.actions[actionName].busy = false;
            expect(definition.enabled()).toBe(true);
        }
    });
});

describe("combineShortcutHelpItems", () => {
    it("combines notes help with options-page items and excludes duplicate help", () => {
        const items = combineShortcutHelpItems([
            {
                id: "custom-options-action",
                description: "Custom options action",
                keys: "Ctrl+X",
                group: "General",
                enabled: true,
            },
        ]);

        expect(items.some((item) => item.id === "new-note")).toBe(true);
        expect(items.some((item) => item.id === "show-shortcuts")).toBe(false);
        expect(items.at(-1)).toEqual({
            id: "custom-options-action",
            description: "Custom options action",
            keys: "Ctrl+X",
            group: "Options Page",
            enabled: true,
        });
    });
});
