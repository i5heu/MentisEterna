// Chromium lifecycle + instrumented pages for E2E runs.
//
// Browser: unconfined Chrome for Testing in ~/chrome-for-testing (pinned to
// the same version as the former snap chromium). Profiles live in /dev/shm
// (tmpfs): snap Chromium's /tmp is private to its mount namespace and
// invisible to the host, while puppeteer must read DevToolsActivePort from
// the profile dir on the host side. /dev/shm clears on reboot; runs also
// wipe their profile dirs.
// Fresh browser contexts (the second "device" in teleport tests) get
// their own localStorage — that is what makes a second device identity
// possible.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import puppeteer from "puppeteer-core";

export function findChrome() {
    return (
        process.env.CHROME_PATH ||
        [
            path.join(os.homedir(), "chrome-for-testing/chrome-linux64/chrome"),
            "/usr/bin/chromium-browser",
            "/usr/bin/google-chrome",
            "/usr/bin/chromium",
        ].find((p) => fs.existsSync(p))
    );
}

export async function launchBrowser({ profileDir } = {}) {
    const chromePath = findChrome();
    if (!chromePath) throw new Error("No Chromium binary found (set CHROME_PATH).");
    return puppeteer.launch({
        executablePath: chromePath,
        headless: true,
        userDataDir:
            profileDir || path.join("/dev/shm", "mentis-e2e-chromium"),
        args: [
            "--no-sandbox",
            "--disable-gpu",
            "--disable-dev-shm-usage",
            "--window-size=1440,900",
            // Fake camera/mic: auto-grant getUserMedia and back it with a
            // synthetic device, so the QR-scanner preview case can run
            // headless/CI. No effect unless a test calls getUserMedia.
            "--use-fake-ui-for-media-stream",
            "--use-fake-device-for-media-stream",
        ],
    });
}

// Attach the shared instrumentation every E2E page needs:
//  - auto-accept native dialogs (the unsaved-note confirm() among them), logged
//  - collect console.error / pageerror into `sink` (the app's pre-login 401s
//    are filtered by the caller via `loggedInRef`)
export function instrumentPage(page, sink, { loggedInRef = { value: false } } = {}) {
    page.on("console", (m) => {
        if (m.type() === "error" && (loggedInRef.value || !m.text().includes("401"))) {
            sink.push(`console.error: ${m.text()}`);
        }
    });
    page.on("dialog", (d) => {
        sink.push(`dialog[${d.type()}]: ${d.message().slice(0, 80)}`);
        d.accept().catch(() => {});
    });
    page.on("pageerror", (e) => sink.push(`pageerror: ${e.message}`));
}

export const VIEWPORT = { width: 1440, height: 900 };

export async function newPage(browser, viewport = VIEWPORT) {
    const page = await browser.newPage();
    await page.setViewport(viewport);
    return page;
}
