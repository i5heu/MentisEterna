import { jest } from "@jest/globals";
import { nextTick, reactive, ref } from "vue";
import { useNoteTypeSync } from "../note-types/shared/useNoteTypeSync.js";

// Behavioral regressions for the removed useNoteTypeDraft anti-pattern. In
// particular, reference-only echo guards fail the fresh-renderer-object cases,
// note-id-only hydration fails the genuine-external-update cases, and a blunt
// hydrating flag fails the reentrant-local-edit case.

function copy(value) {
    return value === undefined
        ? undefined
        : JSON.parse(JSON.stringify(value));
}

async function settle() {
    // Include the parent-echo turn, not just the first local watcher flush.
    for (let turn = 0; turn < 5; turn += 1) await nextTick();
}

const activeSyncs = [];

function createHarness({
    config = {},
    view = {},
    normalize,
    serialize,
    snapshot,
    shouldEmit,
    echo = true,
} = {}) {
    const parent = reactive({
        note: { id: 1 },
        config: copy(config),
        view: copy(view),
        dirty: false,
    });

    // NoteTypeRenderer's resolvedCustomData is recomputed as a fresh merge.
    // Getters reproduce that behavior instead of handing the kernel a stable
    // object that a reference-equality guard could accidentally rely on.
    const props = {
        get note() {
            return parent.note;
        },
        get customData() {
            return { ...parent.view, ...parent.config };
        },
        get uiSchema() {
            return parent.view;
        },
    };

    const draft = ref(null);
    const controls = { afterApply: null };
    const applyDraft = jest.fn((next) => {
        draft.value = next;
        if (controls.afterApply) controls.afterApply(draft.value);
    });
    const events = [];
    const emit = jest.fn((event, payload) => {
        events.push({ event, payload: copy(payload) });
        // echo=false models a renderer with no parent listener. A real update
        // listener marks the main editor dirty; syncCustomData does not.
        if (!echo) return;
        if (event === "update:customData") {
            parent.dirty = true;
            parent.config = copy(payload);
        } else if (event === "syncCustomData") {
            parent.config = copy(payload);
        }
    });

    const sync = useNoteTypeSync(props, emit, {
        draft,
        applyDraft,
        normalize: normalize || ((raw) => copy(raw)),
        serialize: serialize || ((data) => copy(data)),
        snapshot,
        shouldEmit,
        syncEventName: "syncCustomData",
    });
    activeSyncs.push(sync);

    return {
        parent,
        props,
        draft,
        controls,
        applyDraft,
        events,
        emit,
        sync,
        updates: () => events.filter(({ event }) => event === "update:customData"),
        setExternal(nextConfig, nextView = parent.view) {
            parent.config = copy(nextConfig);
            parent.view = copy(nextView);
        },
        setNote(id, nextConfig = parent.config, nextView = parent.view) {
            parent.note = { id };
            parent.config = copy(nextConfig);
            parent.view = copy(nextView);
        },
    };
}

afterEach(() => {
    for (const sync of activeSyncs.splice(0)) sync.stop();
});

test("hydrates the initial note without emitting hydration mutations", async () => {
    const h = createHarness({
        config: { title: "config", nested: { count: 1 } },
        view: { derived: "view" },
    });
    await settle();

    expect(h.applyDraft).toHaveBeenCalledTimes(1);
    expect(h.draft.value).toEqual({
        title: "config",
        nested: { count: 1 },
        derived: "view",
    });
    expect(h.events).toEqual([]);
});

test("a local edit survives a fresh parent echo with one emit and no rehydration", async () => {
    const h = createHarness({
        config: { title: "before", nested: { count: 1 } },
        view: { derived: "view" },
        // Config-only payload: derived view data must not leak into the emit.
        serialize: (data) => ({
            title: data.title,
            nested: copy(data.nested),
        }),
    });
    await settle();

    h.draft.value.title = "after";
    await settle();

    expect(h.updates()).toEqual([
        {
            event: "update:customData",
            payload: { title: "after", nested: { count: 1 } },
        },
    ]);
    expect(h.applyDraft).toHaveBeenCalledTimes(1);
    expect(h.draft.value).toEqual({
        title: "after",
        nested: { count: 1 },
        derived: "view",
    });
});

test("equal external content with fresh object identities is a no-op", async () => {
    const h = createHarness({
        config: { title: "same", nested: { count: 1 } },
        view: { derived: "same-view" },
    });
    await settle();

    for (let index = 0; index < 3; index += 1) {
        h.setExternal(copy(h.parent.config), copy(h.parent.view));
        await settle();
    }

    expect(h.applyDraft).toHaveBeenCalledTimes(1);
    expect(h.events).toEqual([]);
});

test("a genuine external customData change hydrates without emitting", async () => {
    const h = createHarness({
        config: { title: "before", nested: { count: 1 } },
    });
    await settle();

    h.setExternal({ title: "server", nested: { count: 2 } });
    await settle();

    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.draft.value).toEqual({
        title: "server",
        nested: { count: 2 },
    });
    expect(h.events).toEqual([]);
});

test("a genuine view-channel change is accepted through the fresh merged prop", async () => {
    const h = createHarness({
        config: { title: "config" },
        view: { resolution: "old" },
    });
    await settle();

    h.setExternal({ title: "config" }, { resolution: "new" });
    await settle();

    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.draft.value).toEqual({
        title: "config",
        resolution: "new",
    });
    expect(h.events).toEqual([]);
});

test("an in-place nested external edit cannot rewrite the comparison baseline", async () => {
    const h = createHarness({
        config: { title: "before", nested: { count: 1 } },
    });
    await settle();

    h.parent.config.nested.count = 9;
    await settle();

    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.draft.value.nested.count).toBe(9);
    expect(h.events).toEqual([]);
});

test("a distinct uiSchema is not merged into the renderer-resolved customData", async () => {
    // NoteTypeRenderer has already merged plugin.view into customData. An
    // explicit uiSchema can be a different schema and must not leak into the
    // editable draft through a second, divergent merge.
    const props = {
        note: { id: 1 },
        customData: { title: "config", derived: "view" },
        uiSchema: { unexpected: "schema" },
    };
    const draft = ref(null);
    const emit = jest.fn();
    const sync = useNoteTypeSync(props, emit, { draft });
    activeSyncs.push(sync);
    await settle();

    expect(draft.value).toEqual({ title: "config", derived: "view" });
    expect(emit).not.toHaveBeenCalled();
});

test("note switches hydrate even when content is equal and never emit", async () => {
    const h = createHarness({
        config: { title: "same" },
        view: { derived: "same" },
    });
    await settle();

    h.setNote(2, { title: "same" }, { derived: "same" });
    await settle();
    expect(h.applyDraft).toHaveBeenCalledTimes(2);

    h.setNote(3, { title: "different" }, { derived: "new" });
    await settle();
    expect(h.applyDraft).toHaveBeenCalledTimes(3);
    expect(h.draft.value).toEqual({
        title: "different",
        derived: "new",
    });
    expect(h.events).toEqual([]);
});

test("write-only local state survives echoes but resets on note identity", async () => {
    const h = createHarness({
        config: { title: "before" },
        normalize: (raw, { currentDraft }) => ({
            ...copy(raw),
            api_key: currentDraft?.api_key || "",
        }),
        serialize: (data) => ({
            title: data.title,
            ...(data.api_key ? { api_key: data.api_key } : {}),
        }),
    });
    await settle();

    h.draft.value.api_key = "secret";
    await settle();
    expect(h.updates()).toHaveLength(1);
    expect(h.updates()[0].payload).toEqual({
        title: "before",
        api_key: "secret",
    });
    expect(h.applyDraft).toHaveBeenCalledTimes(1);

    // A server-shaped refresh omits the write-only key. Equal config content
    // must not erase the in-progress local key or trigger another emit.
    h.setExternal({ title: "before" });
    await settle();
    expect(h.draft.value.api_key).toBe("secret");
    expect(h.applyDraft).toHaveBeenCalledTimes(1);
    expect(h.updates()).toHaveLength(1);

    h.setNote(2, { title: "next" });
    await settle();
    expect(h.draft.value).toEqual({ title: "next", api_key: "" });
    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.updates()).toHaveLength(1);
});

test("a local edit made during hydration survives and emits exactly once", async () => {
    const h = createHarness({
        config: { title: "initial", nested: { count: 0 } },
    });
    await settle();

    h.controls.afterApply = (current) => {
        h.controls.afterApply = null;
        current.title = "typed-during-hydration";
    };
    h.setExternal({ title: "server", nested: { count: 1 } });
    await settle();

    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.draft.value).toEqual({
        title: "typed-during-hydration",
        nested: { count: 1 },
    });
    expect(h.updates()).toEqual([
        {
            event: "update:customData",
            payload: {
                title: "typed-during-hydration",
                nested: { count: 1 },
            },
        },
    ]);
});

test("persisted-action sync updates the echo baseline without an update emit", async () => {
    const h = createHarness({ config: { title: "before" } });
    await settle();

    h.draft.value.title = "persisted";
    expect(h.sync.emitSync()).toBe(true);
    await settle();

    expect(h.events).toEqual([
        {
            event: "syncCustomData",
            payload: { title: "persisted" },
        },
    ]);
    expect(h.applyDraft).toHaveBeenCalledTimes(1);
});

test("view-mode mutation stays clean through action sync, echo, and re-enabled edits", async () => {
    let allowEdit = false;
    const h = createHarness({
        config: { title: "before" },
        shouldEmit: () => allowEdit,
    });
    await settle();

    h.draft.value.title = "persisted-action";
    await settle();
    expect(h.updates()).toHaveLength(0);
    expect(h.parent.dirty).toBe(false);

    expect(h.sync.emitSync()).toBe(true);
    await settle();
    expect(h.events).toEqual([
        {
            event: "syncCustomData",
            payload: { title: "persisted-action" },
        },
    ]);
    expect(h.parent.dirty).toBe(false);
    expect(h.applyDraft).toHaveBeenCalledTimes(1);

    // emitSync installed the current local baseline. Re-enabling automatic
    // edits must not release a stale second update for the same draft.
    allowEdit = true;
    expect(h.sync.emitUpdate()).toBe(false);
    await settle();
    expect(h.events).toHaveLength(1);
    expect(h.parent.dirty).toBe(false);
});

test("force emit bypasses shouldEmit once and installs the dedup baseline", async () => {
    let allowEdit = false;
    const h = createHarness({
        config: { title: "before" },
        shouldEmit: () => allowEdit,
    });
    await settle();

    h.draft.value.title = "forced";
    expect(h.sync.emitUpdate({ force: true })).toBe(true);
    await settle();
    expect(h.updates()).toHaveLength(1);
    expect(h.parent.dirty).toBe(true);
    expect(h.applyDraft).toHaveBeenCalledTimes(1);

    allowEdit = true;
    expect(h.sync.emitUpdate()).toBe(false);
    await settle();
    expect(h.updates()).toHaveLength(1);

    h.draft.value.title = "next-edit";
    await settle();
    expect(h.updates()).toHaveLength(2);
    expect(h.updates()[1].payload).toEqual({ title: "next-edit" });
});

test("a stale emission cannot hide a genuine external update when no echo listener exists", async () => {
    let allowEdit = true;
    const h = createHarness({
        config: { title: "initial" },
        echo: false,
        shouldEmit: () => allowEdit,
    });
    await settle();

    h.draft.value.title = "emitted-without-listener";
    await settle();
    expect(h.updates()).toHaveLength(1);

    // A newer view-mode local draft invalidates the old emission. The later
    // server value intentionally equals that old emission, so only a stale
    // lastEmitted shortcut could incorrectly skip this genuine update.
    allowEdit = false;
    h.draft.value.title = "newer-local-draft";
    await settle();
    h.setExternal({ title: "emitted-without-listener" });
    await settle();

    expect(h.draft.value.title).toBe("emitted-without-listener");
    expect(h.applyDraft).toHaveBeenCalledTimes(2);
    expect(h.updates()).toHaveLength(1);
});
