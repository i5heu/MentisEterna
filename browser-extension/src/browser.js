(function (root, factory) {
    if (typeof module === "object" && module.exports) {
        module.exports = factory;
    } else {
        root.MentisClipperBrowser = factory;
    }
})(globalThis, function (ext, promiseBased) {
    "use strict";

    function lastError() {
        const error = ext.runtime && ext.runtime.lastError;
        return error ? new Error(error.message || String(error)) : null;
    }

    function call(target, method, args) {
        if (promiseBased) {
            try {
                return Promise.resolve(target[method](...args));
            } catch (error) {
                return Promise.reject(error);
            }
        }
        return new Promise((resolve, reject) => {
            try {
                target[method](...args, (...results) => {
                    const error = lastError();
                    if (error) {
                        reject(error);
                        return;
                    }
                    resolve(results.length > 1 ? results : results[0]);
                });
            } catch (error) {
                reject(error);
            }
        });
    }

    function createMenu(properties) {
        if (promiseBased) {
            try {
                return Promise.resolve(ext.contextMenus.create(properties));
            } catch (error) {
                return Promise.reject(error);
            }
        }
        return new Promise((resolve, reject) => {
            try {
                ext.contextMenus.create(properties, () => {
                    const error = lastError();
                    if (error) reject(error);
                    else resolve();
                });
            } catch (error) {
                reject(error);
            }
        });
    }

    return {
        storageGet: (keys) => call(ext.storage.local, "get", [keys]),
        storageSet: (values) => call(ext.storage.local, "set", [values]),
        tabsQuery: (query) => call(ext.tabs, "query", [query]),
        tabsSendMessage: (tabId, message, options = { frameId: 0 }) => call(ext.tabs, "sendMessage", [tabId, message, options]),
        tabsCreate: (properties) => call(ext.tabs, "create", [properties]),
        executeScript: (tabId, files, frameId = 0) => call(ext.scripting, "executeScript", [
            { target: { tabId, frameIds: [frameId] }, files },
        ]),
        contextMenusRemoveAll: () => call(ext.contextMenus, "removeAll", []),
        contextMenusCreate: createMenu,
        actionSetBadge: (text, title) => Promise.all([
            call(ext.action, "setBadgeText", [{ text }]),
            call(ext.action, "setTitle", [{ title }]),
        ]),
        openOptionsPage: () => call(ext.runtime, "openOptionsPage", []),
    };
});
