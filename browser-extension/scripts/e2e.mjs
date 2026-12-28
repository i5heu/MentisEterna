import assert from "node:assert/strict";
import { createRequire } from "node:module";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { bootServer } from "../../frontend/scripts/e2e/lib/server.mjs";

const extensionRoot = fileURLToPath(new URL("../", import.meta.url));
const repoRoot = path.resolve(extensionRoot, "..");
const require = createRequire(path.join(repoRoot, "frontend", "package.json"));
const puppeteer = require("puppeteer-core");
const extensionPath = path.join(extensionRoot, "dist", "chrome");
const profileDir = path.join(os.homedir(), `mentis-clipper-e2e-${process.pid}`);
const chromePath = process.env.CHROME_PATH || [
    "/usr/bin/chromium-browser",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
].find((candidate) => fs.existsSync(candidate));

assert.ok(chromePath, "No Chromium binary found (set CHROME_PATH).");
assert.ok(fs.existsSync(path.join(extensionPath, "manifest.json")), "Run make build-ext first.");

function within(promise, milliseconds, label) {
    let timer;
    const watchdog = new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error(`Timed out: ${label}`)), milliseconds);
    });
    return Promise.race([promise, watchdog]).finally(() => clearTimeout(timer));
}

const longText = "Real browser article text with enough readable content for extraction. ".repeat(8);
const selectionText = "Unique selected phrase for the real browser clipper check.";
const iframeText = "Unique iframe selection phrase for the real browser clipper check.";
const frameHTML = `<!doctype html><html><head><title>Clipper E2E Frame</title></head><body>
<p id="frame-selection">${iframeText}</p></body></html>`;
const pageHTML = `<!doctype html><html><head><title>Clipper E2E Page</title></head><body>
<nav>navigation must not be captured</nav>
<article><h1>Clipper E2E Page</h1><p id="selection">${selectionText}</p><p>${longText}</p></article>
<iframe src="/frame"></iframe>
<script>window.__shouldNotBeCaptured = true;</script>
</body></html>`;

const fixture = http.createServer((req, res) => {
    res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
    res.end(req.url === "/frame" ? frameHTML : pageHTML);
});
await new Promise((resolve) => fixture.listen(0, "127.0.0.1", resolve));
const fixtureOrigin = `http://127.0.0.1:${fixture.address().port}`;
const fixtureUrl = `${fixtureOrigin}/article`;
const iframeUrl = `${fixtureOrigin}/frame`;

const app = await bootServer({
    serverDir: repoRoot,
    env: { INGEST_TOKEN: "e2e-secret" },
    log: () => {},
});
let browser;
try {
    browser = await puppeteer.launch({
        executablePath: chromePath,
        headless: true,
        userDataDir: profileDir,
        args: [
            "--no-sandbox",
            "--disable-gpu",
            "--disable-dev-shm-usage",
            `--disable-extensions-except=${extensionPath}`,
            `--load-extension=${extensionPath}`,
        ],
    });

    let workerTarget;
    for (let i = 0; i < 100 && !workerTarget; i += 1) {
        workerTarget = browser.targets().find((target) =>
            target.type() === "service_worker" && target.url().startsWith("chrome-extension://"));
        if (!workerTarget) await new Promise((resolve) => setTimeout(resolve, 100));
    }
    assert.ok(workerTarget, "Extension service worker did not load");
    const worker = await workerTarget.worker();
    const workerURL = new URL(workerTarget.url());
    const extensionOrigin = `${workerURL.protocol}//${workerURL.host}`;

    // Drive the real options form rather than seeding storage behind its back.
    const options = await browser.newPage();
    await options.goto(`${extensionOrigin}/options.html`, { waitUntil: "networkidle0" });
    await new Promise((resolve) => setTimeout(resolve, 100)); // initial storage load settle
    await options.type("#server-url", app.baseUrl);
    await options.type("#ingest-token", "e2e-secret");
    await options.type("#tags", "e2e");
    await options.click("#open-note"); // default checked -> false
    await options.click("#save-settings");
    await options.waitForFunction(
        () => document.getElementById("status").textContent === "Settings saved.",
        { timeout: 10000 },
    );
    await options.close();

    const page = await browser.newPage();
    await page.goto(fixtureUrl, { waitUntil: "networkidle0" });
    const tabId = await worker.evaluate(async (url) => {
        const tabs = await chrome.tabs.query({ url });
        return tabs[0] && tabs[0].id;
    }, fixtureUrl);
    assert.ok(Number.isInteger(tabId), "Fixture tab ID not found");

    const pageNote = await within(worker.evaluate(async (id) => {
        return await globalThis.MentisClipperBackground.saveClip(id, "page");
    }, tabId), 30000, "full-page capture");
    assert.ok(pageNote.id > 0);
    assert.equal(pageNote.title, "Clipper E2E Page");
    assert.ok(pageNote.body.includes("Real browser article text"));
    assert.ok(!pageNote.body.includes("navigation must not be captured"));
    assert.ok(!pageNote.body.includes("__shouldNotBeCaptured"));
    assert.ok(!pageNote.body.includes(iframeText));

    await page.evaluate(() => {
        const range = document.createRange();
        range.selectNodeContents(document.getElementById("selection"));
        const selection = window.getSelection();
        selection.removeAllRanges();
        selection.addRange(range);
    });
    const selectionNote = await within(worker.evaluate(async (id) => {
        return await globalThis.MentisClipperBackground.saveClip(id, "auto");
    }, tabId), 30000, "selection capture");
    assert.ok(selectionNote.id > 0);
    assert.ok(selectionNote.body.includes(selectionText));
    assert.ok(!selectionNote.body.includes("Real browser article text"));

    const frameElement = await page.$("iframe");
    const frame = await frameElement.contentFrame();
    assert.ok(frame, "iframe did not load");
    await frame.evaluate(() => {
        const range = document.createRange();
        range.selectNodeContents(document.getElementById("frame-selection"));
        const selection = window.getSelection();
        selection.removeAllRanges();
        selection.addRange(range);
    });
    const frameId = await worker.evaluate(async ({ id, text }) => {
        for (let candidate = 1; candidate < 20; candidate += 1) {
            try {
                const response = await chrome.tabs.sendMessage(
                    id,
                    { type: "mentis:capture", mode: "selection" },
                    { frameId: candidate },
                );
                if (response && response.ok && response.clip.content.includes(text)) return candidate;
            } catch (_error) {
                // Try the next frame ID.
            }
        }
        return null;
    }, { id: tabId, text: iframeText });
    assert.ok(Number.isInteger(frameId), "iframe content script did not answer on any frame ID");
    const iframeNote = await within(worker.evaluate(async ({ id, targetFrame }) => {
        return await globalThis.MentisClipperBackground.saveClip(id, "selection", targetFrame);
    }, { id: tabId, targetFrame: frameId }), 30000, "iframe selection capture");
    assert.ok(iframeNote.id > 0);
    assert.equal(iframeNote.title, "Clipper E2E Frame");
    assert.ok(iframeNote.body.includes(iframeText));
    assert.ok(iframeNote.body.includes(iframeUrl));
    assert.ok(!iframeNote.body.includes("Real browser article text"));

    const login = await fetch(`${app.baseUrl}/login`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username: "admin", password: app.adminPassword }),
        signal: AbortSignal.timeout(10000),
    });
    assert.equal(login.status, 200);
    const session = await login.json();
    for (const [expected, sourceURL] of [
        [pageNote, fixtureUrl],
        [selectionNote, fixtureUrl],
        [iframeNote, iframeUrl],
    ]) {
        const response = await fetch(`${app.baseUrl}/notes/${expected.id}`, {
            headers: { Authorization: `Bearer ${session.token}` },
            signal: AbortSignal.timeout(10000),
        });
        assert.equal(response.status, 200);
        const note = await response.json();
        assert.equal(note.type, "standard");
        assert.equal(note.high_private, false);
        assert.ok(note.body.includes("[Open original](<"));
        assert.ok(note.body.includes(sourceURL));
        assert.ok(note.tags.includes("web-clip"));
        assert.ok(note.tags.includes("e2e"));
    }

    console.log(JSON.stringify({
        ok: true,
        extensionTarget: workerTarget.url(),
        pageNoteID: pageNote.id,
        selectionNoteID: selectionNote.id,
        iframeNoteID: iframeNote.id,
        iframeFrameID: frameId,
        optionsForm: "saved through the real UI",
        notesVerifiedThroughAPI: 3,
    }, null, 2));
} finally {
    if (browser) await browser.close();
    await new Promise((resolve) => fixture.close(resolve));
    await app.stop();
    fs.rmSync(profileDir, { recursive: true, force: true });
}
