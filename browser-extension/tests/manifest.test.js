"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const ROOT = path.resolve(__dirname, "..");
const CHROME = JSON.parse(fs.readFileSync(path.join(ROOT, "manifest.json"), "utf8"));
const FIREFOX = JSON.parse(fs.readFileSync(path.join(ROOT, "manifest-firefox.json"), "utf8"));

function referencedFiles(manifest) {
    const references = [];
    if (manifest.background && manifest.background.service_worker) {
        references.push(manifest.background.service_worker);
    }
    references.push(...(manifest.background && manifest.background.scripts || []));
    for (const script of manifest.content_scripts || []) {
        references.push(...script.js || [], ...script.css || []);
    }
    if (manifest.options_ui) references.push(manifest.options_ui.page);
    if (manifest.action && manifest.action.default_popup) references.push(manifest.action.default_popup);
    for (const value of Object.values(manifest.icons || {})) references.push(value);
    return references;
}

test("Chrome and Firefox manifests share all non-background configuration", () => {
    const chrome = { ...CHROME };
    const firefox = { ...FIREFOX };
    delete chrome.background;
    delete firefox.background;
    delete firefox.browser_specific_settings;
    assert.deepEqual(firefox, chrome);
});

test("each manifest uses the expected MV3 background shape", () => {
    assert.equal(CHROME.manifest_version, 3);
    assert.equal(CHROME.background.service_worker, "src/background.js");
    assert.equal(CHROME.background.scripts, undefined);
    assert.equal(FIREFOX.manifest_version, 3);
    assert.deepEqual(FIREFOX.background.scripts, [
        "src/shared.js",
        "src/browser.js",
        "src/background.js",
    ]);
    assert.equal(FIREFOX.background.service_worker, undefined);
    assert.equal(FIREFOX.browser_specific_settings.gecko.id, "web-clipper@mentis-eterna");
});

test("all manifest file references exist", () => {
    for (const manifest of [CHROME, FIREFOX]) {
        for (const reference of referencedFiles(manifest)) {
            assert.ok(fs.existsSync(path.join(ROOT, reference)), reference);
        }
    }
});

test("manifests request only the required capabilities and load shared code first", () => {
    for (const manifest of [CHROME, FIREFOX]) {
        assert.deepEqual(manifest.permissions, ["storage", "contextMenus", "activeTab", "scripting"]);
        assert.deepEqual(manifest.host_permissions, ["http://*/*", "https://*/*"]);
        assert.deepEqual(manifest.content_scripts[0].js, ["src/shared.js", "src/content.js"]);
        assert.deepEqual(manifest.content_scripts[0].matches, ["http://*/*", "https://*/*"]);
        assert.equal(manifest.content_scripts[0].all_frames, true);
        assert.equal(manifest.options_ui.page, "options.html");
        assert.equal(manifest.options_ui.open_in_tab, true);
    }
});

test("options page local script and stylesheet references exist", () => {
    const html = fs.readFileSync(path.join(ROOT, "options.html"), "utf8");
    const references = Array.from(html.matchAll(/(?:src|href)="([^"]+)"/g), (match) => match[1])
        .filter((reference) => !/^(?:https?:|#)/.test(reference));
    assert.ok(references.length >= 4);
    for (const reference of references) {
        assert.ok(fs.existsSync(path.join(ROOT, reference)), reference);
    }
});
