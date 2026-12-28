"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const createBrowser = require("../src/browser.js");

test("Chrome callback APIs resolve values and empty completions", async () => {
    const ext = {
        runtime: { lastError: null },
        storage: {
            local: {
                get: (_keys, callback) => callback({ value: 1 }),
                set: (_values, callback) => callback(),
            },
        },
    };
    const api = createBrowser(ext, false);
    assert.deepEqual(await api.storageGet(null), { value: 1 });
    assert.equal(await api.storageSet({ value: 2 }), undefined);
});

test("Chrome runtime.lastError rejects the operation", async () => {
    const ext = {
        runtime: { lastError: { message: "permission denied" } },
        storage: { local: { get: (_keys, callback) => callback() } },
    };
    const api = createBrowser(ext, false);
    await assert.rejects(() => api.storageGet(null), /permission denied/);
});

test("Firefox promise APIs resolve values and convert synchronous throws", async () => {
    let shouldThrow = false;
    const ext = {
        runtime: {},
        storage: {
            local: {
                get: () => {
                    if (shouldThrow) throw new Error("sync failure");
                    return Promise.resolve({ value: 3 });
                },
            },
        },
    };
    const api = createBrowser(ext, true);
    assert.deepEqual(await api.storageGet(null), { value: 3 });
    shouldThrow = true;
    await assert.rejects(() => api.storageGet(null), /sync failure/);
});

test("context menu creation supports Chrome callbacks and Firefox return values", async () => {
    let chromeProperties;
    const chromeExt = {
        runtime: { lastError: null },
        contextMenus: {
            create: (properties, callback) => {
                chromeProperties = properties;
                callback();
            },
        },
    };
    const chromeAPI = createBrowser(chromeExt, false);
    await chromeAPI.contextMenusCreate({ id: "menu" });
    assert.deepEqual(chromeProperties, { id: "menu" });

    const firefoxAPI = createBrowser({
        runtime: {},
        contextMenus: { create: () => 17 },
    }, true);
    assert.equal(await firefoxAPI.contextMenusCreate({ id: "menu" }), 17);
});

test("frame options reach Chrome messaging and script injection", async () => {
    let messageArgs;
    let scriptArgs;
    const ext = {
        runtime: { lastError: null },
        tabs: {
            sendMessage: (...args) => {
                messageArgs = args;
                args.at(-1)({ ok: true });
            },
        },
        scripting: {
            executeScript: (...args) => {
                scriptArgs = args;
                args.at(-1)([]);
            },
        },
    };
    const api = createBrowser(ext, false);
    assert.deepEqual(
        await api.tabsSendMessage(4, { type: "capture" }, { frameId: 7 }),
        { ok: true },
    );
    assert.deepEqual(messageArgs.slice(0, 3), [4, { type: "capture" }, { frameId: 7 }]);

    await api.executeScript(4, ["src/content.js"], 7);
    assert.deepEqual(scriptArgs[0], {
        target: { tabId: 4, frameIds: [7] },
        files: ["src/content.js"],
    });
});

test("frame options reach Firefox messaging without a callback argument", async () => {
    let received;
    const ext = {
        runtime: {},
        tabs: {
            sendMessage: (...args) => {
                received = args;
                return Promise.resolve({ ok: true });
            },
        },
    };
    const api = createBrowser(ext, true);
    assert.deepEqual(
        await api.tabsSendMessage(8, { type: "capture" }, { frameId: 2 }),
        { ok: true },
    );
    assert.deepEqual(received, [8, { type: "capture" }, { frameId: 2 }]);
});
