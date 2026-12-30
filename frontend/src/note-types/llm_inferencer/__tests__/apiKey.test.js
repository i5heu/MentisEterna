import { jest } from "@jest/globals";
import { nextTick, reactive, ref } from "vue";
import { useNoteTypeSync } from "../../shared/useNoteTypeSync.js";
import { clearStoredApiKey } from "../apiKey.js";

function copy(value) {
    return JSON.parse(JSON.stringify(value));
}

async function settle() {
    for (let turn = 0; turn < 5; turn += 1) await nextTick();
}

test("clearStoredApiKey syncs without update, dirty state, or parent-view mutation", async () => {
    const parent = reactive({
        note: { id: 1 },
        config: { title: "config", api_key: "typed", api_key_set: true },
        dirty: false,
    });
    const props = {
        get note() {
            return parent.note;
        },
        get customData() {
            return { ...parent.config };
        },
        get uiSchema() {
            return null;
        },
    };
    const draft = reactive({ title: "", api_key: "", api_key_set: false });
    const parentView = Object.freeze({
        api_key_set: true,
        tiers: [],
        usages: [],
    });
    const view = ref(parentView);
    const events = [];
    const emit = jest.fn((event, payload) => {
        events.push({ event, payload: copy(payload) });
        if (event === "update:customData") {
            parent.dirty = true;
            parent.config = copy(payload);
        } else if (event === "syncCustomData") {
            parent.config = copy(payload);
        }
    });
    const sync = useNoteTypeSync(props, emit, {
        draft,
        serialize: (data) => ({
            title: data.title,
            api_key_set: data.api_key_set,
            ...(data.api_key ? { api_key: data.api_key } : {}),
        }),
        syncEventName: "syncCustomData",
    });

    try {
        await settle();
        expect(events).toEqual([]);
        const runAction = jest.fn().mockResolvedValue({ cleared: true });

        expect(
            await clearStoredApiKey({ runAction, draft, view, sync }),
        ).toBe(true);
        await settle();

        expect(runAction).toHaveBeenCalledWith("clear_api_key", {});
        expect(view.value).not.toBe(parentView);
        expect(view.value.api_key_set).toBe(false);
        expect(parentView.api_key_set).toBe(true);
        expect(events).toEqual([
            {
                event: "syncCustomData",
                payload: { title: "config", api_key_set: false },
            },
        ]);
        expect(parent.dirty).toBe(false);
    } finally {
        sync.stop();
    }
});

test("a failed clear action leaves draft, view, and parent events untouched", async () => {
    const draft = reactive({ api_key: "typed", api_key_set: true });
    const parentView = Object.freeze({ api_key_set: true });
    const view = ref(parentView);
    const sync = { emitSync: jest.fn() };
    const runAction = jest.fn().mockResolvedValue(null);

    expect(await clearStoredApiKey({ runAction, draft, view, sync })).toBe(
        false,
    );
    expect(draft).toEqual({ api_key: "typed", api_key_set: true });
    expect(view.value).toBe(parentView);
    expect(sync.emitSync).not.toHaveBeenCalled();
});
