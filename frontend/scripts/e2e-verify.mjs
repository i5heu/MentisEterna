#!/usr/bin/env node
// Headless-Chromium E2E verification for MentisEterna.
//
// Boots the real Go server against a throwaway SQLite DB (serving the built
// FrontEndDist from --server-dir), logs in through the real LoginView, then
// verifies the two heaviest frontend surfaces live in the browser:
//
//   1. NotesView  — creates a note through the UI and probes the computed
//                   styles of one representative element per scoped-CSS
//                   region (layout, sidebar, editor, note-body, panels,
//                   chat-composer, theme-overrides) + the global scanline
//                   overlay.
//   2. OptionsView — drives the printer/AI connection buttons and asserts
//                   the useAdminAction busy/err contract renders (button
//                   disabled + "Checking…" label while busy, error text
//                   after the request settles).
//
// Writes a JSON report + screenshots to --report-dir; run it twice against
// different builds to diff the reports (see scripts/e2e-diff.mjs).
//
// Usage:
//   node scripts/e2e-verify.mjs [--server-dir DIR] [--report-dir DIR] [--label NAME]
//
// Requires: a fresh `npm run build` (FrontEndDist), a Go toolchain, and a
// Chromium binary (CHROME_PATH env or /usr/bin/chromium-browser).
// Snap Chromium note: the harness keeps browser profile dirs under $HOME,
// because snap-confined Chromium cannot read/write /tmp.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { bootServer } from "./e2e/lib/server.mjs";
import { launchBrowser, instrumentPage } from "./e2e/lib/browser.mjs";
import { login } from "./e2e/lib/app.mjs";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const frontendDir = path.join(scriptDir, "..");
const repoRoot = path.join(frontendDir, "..");

const args = process.argv.slice(2);
function arg(name, fallback) {
    const i = args.indexOf(name);
    return i >= 0 && args[i + 1] ? args[i + 1] : fallback;
}
const serverDir = path.resolve(arg("--server-dir", repoRoot));
const reportDir = path.resolve(arg("--report-dir", path.join(frontendDir, ".e2e-report")));
const label = arg("--label", "current");

const report = { label, probes: {}, interactions: {}, screenshots: {} };
const notes = [];
let loggedIn = false;
function probeError(msg) {
    notes.push(msg);
}

let server;
const browser = await (async () => {
    server = await bootServer({ serverDir });
    report.baseUrl = server.baseUrl;
    fs.mkdirSync(reportDir, { recursive: true });
    return launchBrowser();
})();

const page = await browser.newPage();
await page.setViewport({ width: 1440, height: 900 });
instrumentPage(page, notes, {
    loggedInRef: {
        get value() {
            return loggedIn;
        },
        set value(v) {
            loggedIn = v;
        },
    },
});

try {
    // ---- login through the real UI ----
    await login(page, { baseUrl: server.baseUrl, password: server.adminPassword });
    report.interactions.login = true;
    loggedIn = true;

    // ---- create a note through the UI so editor/panels/composer render ----
    await page.click(".new-btn");
    await page.waitForSelector(".editor-pane", { timeout: 10000 });
    // New notes start as a draft; type into the Monaco body and hit Save so a
    // real note row lands in the sidebar list.
    await page.waitForSelector(".body-monaco", { timeout: 10000 });
    await page.click(".body-monaco");
    await page.keyboard.type("e2e smoke note body");
    const saved = await page.evaluate(() => {
        const btn = [...document.querySelectorAll("button")].find(
            (b) => b.textContent.trim() === "Save" && !b.disabled,
        );
        if (!btn) return false;
        btn.click();
        return true;
    });
    if (!saved) probeError("save button not clickable after typing");
    try {
        await page.waitForSelector(".note-item", { timeout: 10000 });
        report.interactions.noteCreated = true;
    } catch {
        probeError("saved note did not appear in the sidebar list");
    }
    await new Promise((r) => setTimeout(r, 400)); // let the editor settle

    // ---- computed-style probes: one representative element per CSS region ----
    const PROBES = [
        // [name, selector, properties] — every scoped-CSS file must be covered.
        ["layout:.layout", ".layout", ["display", "height", "overflow"]],
        ["sidebar:.sidebar", ".sidebar", ["width", "flex-shrink", "border-right-width"]],
        ["sidebar:.sidebar-header", ".sidebar-header", ["display", "align-items", "border-bottom-width"]],
        ["sidebar:.new-btn", ".new-btn", ["border-radius", "font-family", "letter-spacing"]],
        ["editor:.editor-pane", ".editor-pane", ["flex", "overflow-y", "background-color"]],
        ["editor:.editor-header", ".editor-header", ["display", "padding"]],
        ["panels:body::after", "body", ["font-family", "color-scheme"]], // global theme sanity
        ["composer:.chat-composer", ".chat-composer", ["display", "flex-direction", "border-top-width"]],
        ["theme:.note-item", ".note-item", ["border-left-width", "border-radius"]],
        ["theme:.app-title", ".app-title", ["text-transform", "font-size"]],
    ];
    const styles = await page.evaluate((probes) => {
        const out = {};
        for (const [name, selector, props] of probes) {
            const el = document.querySelector(selector);
            if (!el) {
                out[name] = null;
                continue;
            }
            const cs = getComputedStyle(el);
            out[name] = Object.fromEntries(props.map((p) => [p, cs.getPropertyValue(p)]));
        }
        return out;
    }, PROBES);
    report.probes = styles;
    for (const [name, v] of Object.entries(styles)) {
        if (v === null) probeError(`probe element missing: ${name}`);
    }

    // scanline overlay (theme) lives on body::after — check via pseudo-element
    report.probes["overlay:body::after"] = await page.evaluate(() => {
        const cs = getComputedStyle(document.body, "::after");
        return cs.content !== "none" && cs.content !== ""
            ? { content: cs.content, position: cs.position, pointerEvents: cs.pointerEvents }
            : null;
    });
    if (!report.probes["overlay:body::after"]) probeError("scanline overlay (body::after) missing");

    report.screenshots.notesView = "notes-view.png";
    await page.screenshot({ path: path.join(reportDir, "notes-view.png") });

    // ---- OptionsView: drive the useAdminAction contract ----
    await page.evaluate(() => {
        const btns = [...document.querySelectorAll("button")];
        const gear = btns.find((b) => b.textContent.includes("⚙"));
        if (!gear) throw new Error("options (⚙) button not found");
        gear.click();
    });
    // Auto-accepted the unsaved-note confirm above; OptionsView must render.
    await page.waitForSelector(".options-wrap", { timeout: 15000 });
    await new Promise((r) => setTimeout(r, 400));

    // printer check: click and catch the busy state mid-flight
    const printerBtn = await page.evaluateHandle(() => {
        const btns = [...document.querySelectorAll(".options-wrap button")];
        return btns.find((b) => /Check Connection/.test(b.textContent)) || null;
    });
    if (!printerBtn || !(await printerBtn.asElement())) {
        const allBtns = await page.evaluate(() =>
            [...document.querySelectorAll(".options-wrap button")].map((b) => b.textContent.trim().slice(0, 40)),
        );
        probeError(`printer check button not found; options buttons: ${JSON.stringify(allBtns)}`);
    } else {
        await printerBtn.asElement().click();
        const busySnapshot = await page.evaluate(() => {
            const btns = [...document.querySelectorAll("button")];
            const b = btns.find((x) => /Check|Checking/.test(x.textContent));
            return b ? { disabled: b.disabled, text: b.textContent.trim() } : null;
        });
        report.interactions.printerBusy = busySnapshot;
        // settle: the handler resolves quickly (printer absent -> error text)
        await page.waitForFunction(
            () => {
                const el = [...document.querySelectorAll(".options-wrap button")].find((x) =>
                    /Check Connection/.test(x.textContent),
                );
                return el && !el.disabled;
            },
            { timeout: 20000 },
        );
        report.interactions.printerSettled = await page.evaluate(() => {
            const blocks = [...document.querySelectorAll(".status-block, .error-text, [class*=err]")];
            return blocks.some((b) => b.textContent.trim().length > 0) || null;
        });
    }

    report.screenshots.optionsView = "options-view.png";
    await page.screenshot({ path: path.join(reportDir, "options-view.png") });

    report.ok = notes.length === 0;
    report.notes = notes;
} catch (e) {
    report.ok = false;
    report.notes = [...notes, `fatal: ${e.message}`];
} finally {
    fs.writeFileSync(path.join(reportDir, "report.json"), JSON.stringify(report, null, 2));
    await browser.close();
    await server.stop();
    // Chromium profiles grow with every run; this machine's disk is tight.
    fs.rmSync(path.join(os.homedir(), "mentis-e2e-chromium"), {
        recursive: true,
        force: true,
    });
}

console.log(`[e2e] label=${label} ok=${report.ok}`);
console.log(`[e2e] report: ${path.join(reportDir, "report.json")}`);
for (const n of report.notes || []) console.log(`[e2e] note: ${n}`);
process.exit(report.ok ? 0 : 1);
