const mockListeners = {};

jest.mock("vue", () => {
    const actual = jest.requireActual("vue");
    return {
        ...actual,
        onMounted: (fn) => fn(),
        onUnmounted: (fn) => {
            mockListeners.unmount = fn;
        },
    };
});

import { ref } from "vue";
import { useKeyboardShortcuts } from "../composables/useKeyboardShortcuts.js";

describe("useKeyboardShortcuts", () => {
    beforeEach(() => {
        global.window = {
            addEventListener: jest.fn((type, fn) => {
                mockListeners[type] = fn;
            }),
            removeEventListener: jest.fn(),
        };
        global.document = { activeElement: null };
        Object.defineProperty(globalThis, "navigator", {
            value: { platform: "Linux" },
            configurable: true,
        });
    });

    afterEach(() => {
        mockListeners.unmount?.();
        for (const key of Object.keys(mockListeners)) {
            delete mockListeners[key];
        }
    });

    it("evaluates enabled predicates at dispatch instead of catalog construction", () => {
        let enabled = false;
        const handler = jest.fn();
        const definitions = ref([
            {
                id: "save-note",
                keys: ["Mod+S"],
                allowInInput: true,
                enabled: () => enabled,
                handler,
            },
        ]);
        const shortcuts = useKeyboardShortcuts(definitions);
        // Build the computed catalog while the predicate is false. Focus can
        // change without invalidating any Vue ref, so dispatch must re-read it.
        void shortcuts.helpItems.value;
        enabled = true;

        const event = {
            key: "s",
            ctrlKey: true,
            metaKey: false,
            altKey: false,
            shiftKey: false,
            defaultPrevented: false,
            preventDefault: jest.fn(),
            stopPropagation: jest.fn(),
        };
        mockListeners.keydown(event);

        expect(handler).toHaveBeenCalledTimes(1);
        expect(event.preventDefault).toHaveBeenCalledTimes(1);
    });
});
