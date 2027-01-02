import { jest } from "@jest/globals";
import { nextTick, reactive, ref } from "vue";
import { useNoteTypeSync } from "../../shared/useNoteTypeSync.js";
import { clearStoredApiKey, clearStoredJevKey } from "../apiKey.js";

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

test("clearStoredJevKey syncs without update, dirty state, or parent-view mutation", async () => {
    const parent = reactive({
        note: { id: 1 },
        config: {
            title: "config",
            jev: {
                base_url: "https://api.typesafe.ai",
                model: "jev-1.16.0",
                api_key: "typed",
                api_key_set: true,
            },
        },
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
    const draft = reactive({
        title: "",
        jev: { base_url: "", model: "", api_key: "", api_key_set: false },
    });
    const parentView = Object.freeze({
        jev: Object.freeze({
            configured: true,
            key_set: true,
            base_url: "https://api.typesafe.ai",
            model: "jev-1.16.0",
        }),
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
    // The same jev emit rule as the component: the block rides along only
    // when it carries something, the key only when typed, api_key_set never.
    const serialize = (data) => {
        const payload = { title: data.title };
        const j = data.jev || {};
        const baseURL = (j.base_url || "").trim();
        const model = (j.model || "").trim();
        const apiKey = (j.api_key || "").trim();
        if (baseURL || model || apiKey) {
            payload.jev = { base_url: baseURL, model };
            if (apiKey) payload.jev.api_key = apiKey;
        }
        return payload;
    };
    const sync = useNoteTypeSync(props, emit, {
        draft,
        serialize,
        syncEventName: "syncCustomData",
    });

    try {
        await settle();
        expect(events).toEqual([]);
        const runAction = jest
            .fn()
            .mockResolvedValue({ cleared: true, jev_api_key_set: false });

        expect(
            await clearStoredJevKey({ runAction, draft, view, sync }),
        ).toBe(true);
        await settle();

        expect(runAction).toHaveBeenCalledWith("clear_jev_key", {});
        expect(draft.jev).toEqual({
            base_url: "https://api.typesafe.ai",
            model: "jev-1.16.0",
            api_key: "",
            api_key_set: false,
        });
        expect(view.value).not.toBe(parentView);
        expect(view.value.jev.key_set).toBe(false);
        expect(view.value.jev.base_url).toBe("https://api.typesafe.ai");
        expect(parentView.jev.key_set).toBe(true);
        // The key is gone from the payload, base_url/model round-trip, and
        // api_key_set is never emitted.
        expect(events).toEqual([
            {
                event: "syncCustomData",
                payload: {
                    title: "config",
                    jev: {
                        base_url: "https://api.typesafe.ai",
                        model: "jev-1.16.0",
                    },
                },
            },
        ]);
        expect(parent.dirty).toBe(false);
    } finally {
        sync.stop();
    }
});

test("a failed clear_jev_key action leaves draft, view, and sync untouched", async () => {
    const draft = reactive({
        jev: { base_url: "", model: "", api_key: "typed", api_key_set: true },
    });
    const parentView = Object.freeze({ jev: { key_set: true } });
    const view = ref(parentView);
    const sync = { emitSync: jest.fn() };
    const runAction = jest.fn().mockResolvedValue(null);

    expect(await clearStoredJevKey({ runAction, draft, view, sync })).toBe(
        false,
    );
    expect(draft.jev).toEqual({
        base_url: "",
        model: "",
        api_key: "typed",
        api_key_set: true,
    });
    expect(view.value).toBe(parentView);
    expect(sync.emitSync).not.toHaveBeenCalled();
});

test("clearStoredJevKey tolerates a server view without a jev block", async () => {
    // Older servers have no view.jev — the clear must still work and must
    // not invent a jev key on the view object.
    const draft = reactive({
        jev: { base_url: "", model: "", api_key: "typed", api_key_set: true },
    });
    const parentView = Object.freeze({ api_key_set: true });
    const view = ref(parentView);
    const sync = { emitSync: jest.fn() };
    const runAction = jest
        .fn()
        .mockResolvedValue({ cleared: true, jev_api_key_set: false });

    expect(await clearStoredJevKey({ runAction, draft, view, sync })).toBe(
        true,
    );
    expect(draft.jev.api_key).toBe("");
    expect(draft.jev.api_key_set).toBe(false);
    expect(view.value).toBe(parentView);
    expect(sync.emitSync).toHaveBeenCalledTimes(1);
});
