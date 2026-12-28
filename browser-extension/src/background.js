(function (root, factory) {
    if (typeof module === "object" && module.exports) {
        module.exports = factory;
    } else {
        if (typeof importScripts === "function") {
            if (!root.MentisClipper) importScripts("shared.js");
            if (!root.MentisClipperBrowser) importScripts("browser.js");
        }
        const ext = root.browser ?? root.chrome;
        const api = factory(
            root.MentisClipper,
            root.MentisClipperBrowser,
            ext,
            typeof root.browser !== "undefined",
            typeof root.fetch === "function" ? root.fetch.bind(root) : null,
        );
        root.MentisClipperBackground = api;
        api.register();
    }
})(globalThis, function (shared, createBrowser, ext, promiseBased, fetchImpl) {
    "use strict";

    const browser = createBrowser(ext, promiseBased);
    const PAGE_MENU_ID = "mentis-clip-page";
    const SELECTION_MENU_ID = "mentis-clip-selection";
    const DEFAULT_TITLE = "Save selection or page to MentisEterna";
    const CONTENT_FILES = ["src/shared.js", "src/content.js"];
    const OPTIONS_ERROR_KINDS = new Set(["config", "auth", "network"]);

    class ClipError extends Error {
        constructor(message, kind) {
            super(message);
            this.name = "ClipError";
            this.kind = kind;
        }
    }

    function asClipError(error, kind) {
        if (error instanceof ClipError) return error;
        return new ClipError(error instanceof Error ? error.message : String(error), kind);
    }

    async function createContextMenus() {
        await browser.contextMenusRemoveAll();
        await browser.contextMenusCreate({
            id: PAGE_MENU_ID,
            title: "Save page to MentisEterna",
            contexts: ["page"],
        });
        await browser.contextMenusCreate({
            id: SELECTION_MENU_ID,
            title: "Save selection to MentisEterna",
            contexts: ["selection"],
        });
    }

    async function captureFromTab(tabId, mode, frameId = 0) {
        const message = { type: "mentis:capture", mode };
        const options = { frameId };
        let response;
        try {
            response = await browser.tabsSendMessage(tabId, message, options);
        } catch (_firstError) {
            try {
                await browser.executeScript(tabId, CONTENT_FILES, frameId);
                response = await browser.tabsSendMessage(tabId, message, options);
            } catch (_secondError) {
                throw new ClipError("Capture is unavailable on this page. Reload the page and try again.", "capture");
            }
        }
        if (!response || !response.ok) {
            throw new ClipError(response && response.error ? response.error : "The page returned no capture.", "capture");
        }
        return response.clip;
    }

    async function postClip(settings, payload) {
        if (typeof fetchImpl !== "function") {
            throw new ClipError("Fetch is unavailable in the extension worker.", "server");
        }
        let response;
        let text;
        try {
            response = await fetchImpl(`${settings.serverUrl}/ingest/web`, {
                method: "POST",
                headers: {
                    "Authorization": `Bearer ${settings.ingestToken}`,
                    "Content-Type": "application/json",
                },
                credentials: "omit",
                cache: "no-store",
                body: JSON.stringify(payload),
            });
            text = await response.text();
        } catch (error) {
            const message = error instanceof Error ? error.message : String(error);
            throw new ClipError(`Could not reach MentisEterna: ${message}`, "network");
        }

        let note = null;
        if (text) {
            try {
                note = JSON.parse(text);
            } catch (_error) {
                note = null;
            }
        }
        if (!response.ok) {
            const detail = note && note.error ? note.error : text.trim().slice(0, 300);
            const kind = response.status === 401 || response.status === 403 ? "auth" : "server";
            throw new ClipError(`MentisEterna returned HTTP ${response.status}${detail ? `: ${detail}` : ""}`, kind);
        }
        if (!note || !Number.isSafeInteger(note.id) || note.id <= 0) {
            throw new ClipError("MentisEterna returned an invalid note response.", "server");
        }
        return note;
    }

    async function saveClip(tabId, mode, frameId = 0) {
        let settings;
        try {
            const stored = await browser.storageGet(null);
            settings = shared.parseSettings(stored);
        } catch (error) {
            throw asClipError(error, "config");
        }
        const clip = await captureFromTab(tabId, mode, frameId);
        let payload;
        try {
            payload = shared.buildWebClipPayload(clip, settings);
        } catch (error) {
            throw asClipError(error, "capture");
        }
        const note = await postClip(settings, payload);
        if (settings.openNote) {
            try {
                await browser.tabsCreate({ url: `${settings.serverUrl}/note/${note.id}` });
            } catch (error) {
                // The note is already committed. Never report the clip as failed
                // (and invite a duplicate retry) just because navigation failed.
                console.warn("MentisEterna clipper: note saved but could not be opened", error);
            }
        }
        return note;
    }

    async function setBadge(text, title) {
        try {
            await browser.actionSetBadge(text, title);
        } catch (_error) {
            // Badge updates are best-effort; capture errors must still be reported.
        }
    }

    async function runCapture(tabId, mode, frameId = 0) {
        await setBadge("...", "Saving clip to MentisEterna");
        try {
            await saveClip(tabId, mode, frameId);
        } catch (error) {
            const failure = asClipError(error, "unknown");
            try {
                await browser.storageSet({ lastError: failure.message });
            } catch (_error) {
                // The badge still carries the failure when storage is unavailable.
            }
            await setBadge("!", `Clip failed: ${failure.message}`);
            if (OPTIONS_ERROR_KINDS.has(failure.kind)) {
                try {
                    await browser.openOptionsPage();
                } catch (_error) {
                    // Some browsers may deny opening options from a worker event.
                }
            }
            return false;
        }
        try {
            await browser.storageSet({ lastError: "" });
        } catch (_error) {
            // The note is already saved; a stale status must not report failure.
        }
        await setBadge("", DEFAULT_TITLE);
        return true;
    }

    function register() {
        ext.runtime.onInstalled.addListener(() => {
            createContextMenus().catch((error) => {
                console.error("MentisEterna clipper: could not create context menus", error);
            });
        });
        ext.action.onClicked.addListener((tab) => {
            if (tab && Number.isInteger(tab.id)) void runCapture(tab.id, "auto");
        });
        ext.contextMenus.onClicked.addListener((info, tab) => {
            if (!tab || !Number.isInteger(tab.id)) return;
            const frameId = Number.isInteger(info.frameId) ? info.frameId : 0;
            if (info.menuItemId === PAGE_MENU_ID) void runCapture(tab.id, "page", frameId);
            if (info.menuItemId === SELECTION_MENU_ID) void runCapture(tab.id, "selection", frameId);
        });
    }

    return {
        PAGE_MENU_ID,
        SELECTION_MENU_ID,
        DEFAULT_TITLE,
        CONTENT_FILES,
        ClipError,
        createContextMenus,
        captureFromTab,
        postClip,
        saveClip,
        runCapture,
        register,
    };
});
