"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const shared = require("../src/shared.js");
const backgroundFactory = require("../src/background.js");

const SETTINGS = {
    serverUrl: "https://notes.example.com",
    ingestToken: "secret",
    parentId: 9,
    tags: ["reading"],
    openNote: true,
};

const CLIP = {
    title: "Example",
    url: "https://example.com/article",
    content: "Captured text",
};

function jsonResponse(status, value) {
    return {
        ok: status >= 200 && status < 300,
        status,
        text: async () => typeof value === "string" ? value : JSON.stringify(value),
    };
}

function fakeBrowser(overrides = {}) {
    const calls = {
        stored: [],
        messages: [],
        injections: [],
        tabs: [],
        menus: [],
        badges: [],
        optionsOpened: 0,
    };
    const api = {
        storageGet: async () => ({ ...SETTINGS }),
        storageSet: async (values) => {
            calls.stored.push(values);
        },
        tabsSendMessage: async (tabId, message, options) => {
            calls.messages.push({ tabId, message, options });
            return { ok: true, clip: { ...CLIP } };
        },
        executeScript: async (tabId, files, frameId) => {
            calls.injections.push({ tabId, files, frameId });
        },
        tabsCreate: async (properties) => {
            calls.tabs.push(properties);
            return {};
        },
        contextMenusRemoveAll: async () => {},
        contextMenusCreate: async (properties) => {
            calls.menus.push(properties);
        },
        actionSetBadge: async (text, title) => {
            calls.badges.push({ text, title });
        },
        openOptionsPage: async () => {
            calls.optionsOpened += 1;
        },
        ...overrides,
    };
    return { api, calls };
}

function makeBackground(api, fetchImpl) {
    return backgroundFactory(shared, () => api, {}, false, fetchImpl);
}

test("saveClip posts the expected bearer request, forwards frameId, and opens the note", async () => {
    const { api, calls } = fakeBrowser();
    const requests = [];
    const background = makeBackground(api, async (url, options) => {
        requests.push({ url, options });
        return jsonResponse(201, { id: 77 });
    });

    const note = await background.saveClip(5, "auto", 3);
    assert.equal(note.id, 77);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url, "https://notes.example.com/ingest/web");
    assert.equal(requests[0].options.method, "POST");
    assert.equal(requests[0].options.credentials, "omit");
    assert.equal(requests[0].options.cache, "no-store");
    assert.equal(requests[0].options.headers.Authorization, "Bearer secret");
    assert.equal(requests[0].options.headers["Content-Type"], "application/json");
    assert.deepEqual(JSON.parse(requests[0].options.body), {
        title: "Example",
        url: "https://example.com/article",
        content: "Captured text",
        parent_id: 9,
        tags: ["reading"],
    });
    assert.deepEqual(calls.messages, [{
        tabId: 5,
        message: { type: "mentis:capture", mode: "auto" },
        options: { frameId: 3 },
    }]);
    assert.deepEqual(calls.tabs, [{ url: "https://notes.example.com/note/77" }]);
});

test("saveClip honors the open-note setting", async () => {
    const { api, calls } = fakeBrowser({
        storageGet: async () => ({ ...SETTINGS, openNote: false }),
    });
    const background = makeBackground(api, async () => jsonResponse(201, { id: 88 }));
    await background.saveClip(5, "page");
    assert.equal(calls.tabs.length, 0);
});

test("captureFromTab injects into the requested frame after a transport failure", async () => {
    let attempts = 0;
    const messageOptions = [];
    const { api, calls } = fakeBrowser({
        tabsSendMessage: async (_tabId, _message, options) => {
            messageOptions.push(options);
            attempts += 1;
            if (attempts === 1) throw new Error("no receiver");
            return { ok: true, clip: { ...CLIP } };
        },
    });
    const background = makeBackground(api, async () => jsonResponse(201, { id: 1 }));
    const clip = await background.captureFromTab(12, "selection", 7);
    assert.equal(clip.content, "Captured text");
    assert.equal(attempts, 2);
    assert.deepEqual(calls.injections, [{
        tabId: 12,
        files: ["src/shared.js", "src/content.js"],
        frameId: 7,
    }]);
    assert.deepEqual(messageOptions, [
        { frameId: 7 },
        { frameId: 7 },
    ]);
});

test("captureFromTab does not inject after a valid capture error response", async () => {
    const { api, calls } = fakeBrowser({
        tabsSendMessage: async () => ({ ok: false, error: "Select text first" }),
    });
    const background = makeBackground(api, async () => jsonResponse(201, { id: 1 }));
    await assert.rejects(() => background.captureFromTab(12, "selection"), /Select text first/);
    assert.equal(calls.injections.length, 0);
});

test("postClip surfaces HTTP, network, and malformed-success errors with kinds", async () => {
    const { api } = fakeBrowser();
    const settings = shared.parseSettings(SETTINGS);
    const payload = shared.buildWebClipPayload(CLIP, settings);

    const unauthorized = makeBackground(api, async () => jsonResponse(401, "unauthorized"));
    await assert.rejects(
        () => unauthorized.postClip(settings, payload),
        (error) => error.kind === "auth" && /HTTP 401: unauthorized/.test(error.message),
    );

    const malformed = makeBackground(api, async () => jsonResponse(201, { nope: true }));
    await assert.rejects(
        () => malformed.postClip(settings, payload),
        (error) => error.kind === "server" && /invalid note response/.test(error.message),
    );

    const offline = makeBackground(api, async () => {
        throw new Error("connection refused");
    });
    await assert.rejects(
        () => offline.postClip(settings, payload),
        (error) => error.kind === "network" && /Could not reach MentisEterna/.test(error.message),
    );
});

test("createContextMenus installs distinct page and selection actions", async () => {
    const { api, calls } = fakeBrowser();
    const background = makeBackground(api, async () => jsonResponse(201, { id: 1 }));
    await background.createContextMenus();
    assert.deepEqual(calls.menus.map((menu) => ({
        id: menu.id,
        contexts: menu.contexts,
    })), [
        { id: background.PAGE_MENU_ID, contexts: ["page"] },
        { id: background.SELECTION_MENU_ID, contexts: ["selection"] },
    ]);
});

test("runCapture reports capture errors without opening unrelated settings", async () => {
    const { api, calls } = fakeBrowser({
        tabsSendMessage: async () => ({ ok: false, error: "broken capture" }),
    });
    const background = makeBackground(api, async () => {
        throw new Error("fetch must not run");
    });
    assert.equal(await background.runCapture(5, "auto"), false);
    assert.ok(calls.stored.some((value) => value.lastError === "broken capture"));
    assert.equal(calls.optionsOpened, 0);
    assert.equal(calls.badges.at(-1).text, "!");
    assert.match(calls.badges.at(-1).title, /broken capture/);
});

test("runCapture opens settings for configuration failures", async () => {
    const { api, calls } = fakeBrowser({ storageGet: async () => ({}) });
    const background = makeBackground(api, async () => {
        throw new Error("fetch must not run");
    });
    assert.equal(await background.runCapture(5, "auto"), false);
    assert.equal(calls.optionsOpened, 1);
    assert.ok(calls.stored.some((value) => /INGEST_TOKEN/.test(value.lastError || "")));
});

test("runCapture opens settings for authentication failures", async () => {
    const { api, calls } = fakeBrowser();
    const background = makeBackground(api, async () => jsonResponse(401, "unauthorized"));
    assert.equal(await background.runCapture(5, "auto"), false);
    assert.equal(calls.optionsOpened, 1);
    assert.ok(calls.stored.some((value) => /HTTP 401/.test(value.lastError || "")));
});

test("runCapture treats post-save navigation failure as success, not a retryable clip failure", async () => {
    const { api, calls } = fakeBrowser({
        tabsCreate: async () => {
            throw new Error("tab creation denied");
        },
    });
    const background = makeBackground(api, async () => jsonResponse(201, { id: 99 }));
    const originalWarn = console.warn;
    console.warn = () => {};
    try {
        assert.equal(await background.runCapture(5, "auto"), true);
    } finally {
        console.warn = originalWarn;
    }
    assert.ok(calls.stored.some((value) => value.lastError === ""));
    assert.ok(!calls.stored.some((value) => /tab creation denied/.test(value.lastError || "")));
    assert.equal(calls.optionsOpened, 0);
    assert.equal(calls.badges.at(-1).text, "");
});

test("runCapture clears stale errors after a successful save", async () => {
    const { api, calls } = fakeBrowser();
    const background = makeBackground(api, async () => jsonResponse(201, { id: 77 }));
    assert.equal(await background.runCapture(5, "auto"), true);
    assert.ok(calls.stored.some((value) => value.lastError === ""));
    assert.equal(calls.optionsOpened, 0);
    assert.equal(calls.badges.at(-1).text, "");
});

test("context menu listener forwards the event frameId into capture", { timeout: 2000 }, async () => {
    let onContextMenu;
    const ext = {
        runtime: { onInstalled: { addListener: () => {} } },
        action: { onClicked: { addListener: () => {} } },
        contextMenus: {
            onClicked: {
                addListener: (listener) => {
                    onContextMenu = listener;
                },
            },
        },
    };
    const { api, calls } = fakeBrowser();
    let markFailed;
    const failed = new Promise((resolve) => {
        markFailed = resolve;
    });
    api.tabsSendMessage = async (tabId, message, options) => {
        calls.messages.push({ tabId, message, options });
        return { ok: false, error: "stop after frame assertion" };
    };
    api.actionSetBadge = async (text, title) => {
        calls.badges.push({ text, title });
        if (text === "!") markFailed();
    };
    const background = backgroundFactory(shared, () => api, ext, false, async () => {
        throw new Error("fetch must not run");
    });
    background.register();
    assert.equal(typeof onContextMenu, "function");

    onContextMenu({ menuItemId: background.SELECTION_MENU_ID, frameId: 7 }, { id: 5 });
    await failed;
    assert.deepEqual(calls.messages, [{
        tabId: 5,
        message: { type: "mentis:capture", mode: "selection" },
        options: { frameId: 7 },
    }]);
    assert.equal(calls.optionsOpened, 0);
});
