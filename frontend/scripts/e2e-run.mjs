#!/usr/bin/env node
// Headless-Chromium E2E feature suite for MentisEterna.
//
// Boots the real Go server (throwaway DB, built FrontEndDist from
// --server-dir) plus two local mock backends so LLM- and RSS-dependent
// features can be exercised end-to-end:
//
//   - mockllm.mjs  — OpenAI-compatible /v1/embeddings + /v1/chat/completions
//                    (deterministic 2560-dim embeddings, canned completions)
//   - mockfeed.mjs — a local RSS feed (SSRF guard lifted via env var)
//
// Then runs every spec in scripts/e2e/specs/ against the real UI in
// headless Chromium. Specs are self-contained: each gets a fresh logged-in
// page (same browser context → same session/device), creates its own
// uniquely-named notes, and records per-case results.
//
// Usage:
//   node scripts/e2e-run.mjs [--server-dir DIR] [--report-dir DIR] [--label NAME] [--filter SUBSTR]
//                     [--profile-suffix NAME]
//
// Requires: `npm run build` output (FrontEndDist), Go toolchain, Chromium
// (CHROME_PATH or /usr/bin/chromium-browser). Writes report.json +
// screenshots into --report-dir. Exit code 0 only if every case passes.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { bootServer } from "./e2e/lib/server.mjs";
import { launchBrowser, instrumentPage, VIEWPORT } from "./e2e/lib/browser.mjs";
import { login, openApp } from "./e2e/lib/app.mjs";
import { makeRunner, withWatchdog, SPEC_WATCHDOG_MS } from "./e2e/lib/report.mjs";
import { startMockLLM } from "./e2e/lib/mockllm.mjs";
import { startMockFeed } from "./e2e/lib/mockfeed.mjs";
import { startMockMastodon } from "./e2e/lib/mockmastodon.mjs";
import { startMockJev } from "./e2e/lib/mockjev.mjs";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const frontendDir = path.join(scriptDir, "..");
const repoRoot = path.join(frontendDir, "..");

const args = process.argv.slice(2);
function arg(name, fallback) {
    const i = args.indexOf(name);
    return i >= 0 && args[i + 1] ? args[i + 1] : fallback;
}
const serverDir = path.resolve(arg("--server-dir", repoRoot));
const reportDir = path.resolve(arg("--report-dir", path.join(frontendDir, ".e2e-features-report")));
const label = arg("--label", "features");
const filter = arg("--filter", "");
// Parallel invocations must not share a Chromium profile: pass distinct
// suffixes and each run gets (and cleans) its own profile dir.
const profileSuffix = arg("--profile-suffix", "");
const profileDir = path.join(
    "/dev/shm",
    `mentis-e2e-chromium-features${profileSuffix ? `-${profileSuffix}` : ""}`,
);

// Spec order matters: note-types creates the llm_inferencer singleton (later
// specs must not expect it in the type picker), specs share the DB, and
// logout runs LAST (it drops the default context's session).
const specFiles = [
    "auth.mjs",
    "notes-crud.mjs",
    "markdown.mjs",
    "hierarchy.mjs",
    "notelinks.mjs",
    "search.mjs",
    "tags-history-privacy.mjs",
    "attachments.mjs",
    "thread.mjs",
    "related-chat.mjs",
    "url-routing.mjs",
    "shortcuts.mjs",
    "rss.mjs",
    "notetypes.mjs",
    "jev.mjs",
    "mastodon.mjs",
    "options.mjs",
    "livesync.mjs",
    "teleport.mjs",
    "mobile.mjs",
    "logout.mjs",
];

async function main() {
    fs.mkdirSync(reportDir, { recursive: true });
    const log = (m) => console.log(m);
    const runner = makeRunner({ reportDir, label, log });
    const runId = Date.now().toString(36);
    let counter = 0;
    const u = (p) => `${p}-${runId}-${++counter}`;

    // ---- mock backends (LLM + RSS feed) ----
    const mockLLM = await startMockLLM({ log });
    const mockFeed = await startMockFeed({ log });
    const mockMastodon = await startMockMastodon({ log });
    const mockJev = await startMockJev({ log });
    log(`[e2e] mock llm: ${mockLLM.baseUrl}  mock feed: ${mockFeed.feedUrl}  mock jev: ${mockJev.baseUrl}`);

    // ---- app server with local mock LLM as the "LocalAI" backend ----
    // Transport knobs zeroed for speed (cooldowns/retries only matter against
    // a flaky backend; the mock always answers 200). Idle-stop disabled so
    // the app never POSTs /backend/shutdown at the mock. The ALLOW_PRIVATE_HOSTS
    // hatches lift the SSRF guards (feeds, Mastodon instance, and the
    // llm_inferencer note's provider URL all point at loopback mocks here).
    const server = await bootServer({
        serverDir,
        env: {
            MENTIS_RSS_ALLOW_PRIVATE_HOSTS: "1",
            MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS: "1",
            MENTIS_LLM_ALLOW_PRIVATE_HOSTS: "1",
        },
        configExtra: `
[llm]
base_url = "${mockLLM.baseUrl}"
embedding_model = "mock-embed"
request_timeout_sec = 30
max_concurrency = 8
request_cooldown_ms = 0
retry_attempts = 1
retry_delay_ms = 0
stop_backend_on_idle = false
`,
        log,
    });
    log(`[e2e] server: ${server.baseUrl}`);

    // ---- browser ----
    // Profile dir must be NON-hidden under $HOME: snap Chromium's home
    // interface denies writes to top-level dot-dirs (apparmor).
    const browser = await launchBrowser({ profileDir });
    const sink = [];
    const loggedInRef = { value: false };

    const ctx = {
        baseUrl: server.baseUrl,
        adminPassword: server.adminPassword,
        server,
        browser,
        reportDir,
        mockLLM,
        mockFeed,
        mockMastodon,
        mockJev,
        u,
        page: null,
        warn: (m) => runner.warn(m),
        note: (m) => runner.note(m),

        // Fresh page in the default context (shares session + device identity).
        async openPage(viewport = VIEWPORT) {
            const page = await browser.newPage();
            await page.setViewport(viewport);
            instrumentPage(page, sink, { loggedInRef });
            if (loggedInRef.value) {
                await openApp(page, server.baseUrl);
            } else {
                await login(page, { baseUrl: server.baseUrl, password: server.adminPassword });
                loggedInRef.value = true;
            }
            return page;
        },

        // A SECOND DEVICE: fresh browser context → own localStorage → own
        // ECDH device identity. Logs in as the same user (the device channel
        // is same-user by design).
        async openDevice(viewport = VIEWPORT) {
            const context = await browser.createBrowserContext();
            const page = await context.newPage();
            await page.setViewport(viewport);
            const loggedIn = { value: false };
            instrumentPage(page, sink, { loggedInRef: loggedIn });
            await login(page, { baseUrl: server.baseUrl, password: server.adminPassword });
            loggedIn.value = true;
            return { page, context };
        },

        // A fresh browser context WITHOUT logging in (auth-flow tests).
        async openRaw(viewport = VIEWPORT) {
            const context = await browser.createBrowserContext();
            const page = await context.newPage();
            await page.setViewport(viewport);
            // stays "not logged in": pre-login 401 console noise is expected
            instrumentPage(page, sink, { loggedInRef: { value: false } });
            return { page, context };
        },
    };
    ctx.test = (name, fn) => runner.test(name, fn, () => ctx.page);

    const openedPages = [];
    const openedContexts = [];
    const origOpenPage = ctx.openPage;
    ctx.openPage = async (...a) => {
        const p = await origOpenPage(...a);
        openedPages.push(p);
        return p;
    };
    const origOpenDevice = ctx.openDevice;
    ctx.openDevice = async (...a) => {
        const d = await origOpenDevice(...a);
        openedContexts.push(d.context);
        openedPages.push(d.page);
        return d;
    };
    const origOpenRaw = ctx.openRaw;
    ctx.openRaw = async (...a) => {
        const d = await origOpenRaw(...a);
        openedContexts.push(d.context);
        openedPages.push(d.page);
        return d;
    };

    // ---- run specs ----
    for (const file of specFiles) {
        let spec;
        try {
            spec = (await import(`./e2e/specs/${file}`)).default;
        } catch (e) {
            runner.setSpec(file);
            runner.recordFailure(`spec load: ${file}`, e);
            continue;
        }
        if (filter && !spec.name.includes(filter) && !file.includes(filter)) continue;
        runner.setSpec(spec.name);
        log(`\n▶ ${spec.name}`);
        try {
            ctx.page = await ctx.openPage();
        } catch (e) {
            runner.recordFailure("spec page setup", e);
            continue;
        }
        try {
            await withWatchdog(spec.run(ctx), SPEC_WATCHDOG_MS, `spec "${spec.name}"`);
        } catch (e) {
            runner.recordFailure("(spec crashed)", e);
        } finally {
            // close all pages/contexts this spec opened beyond the primary page
            for (const p of openedPages.splice(0)) {
                if (p !== ctx.page) await p.close().catch(() => {});
            }
            for (const c of openedContexts.splice(0)) {
                await c.close().catch(() => {});
            }
            await ctx.page?.close().catch(() => {});
            ctx.page = null;
        }
    }

    // ---- report ----
    // ok is driven by test results only; console/dialog noise is kept in the
    // report as diagnostics (expected noise: auto-accepted unsaved-note
    // confirms, media-not-configured fetch errors, ws reconnects).
    const report = runner.finish({ ok: true });
    report.browserNotes = sink;
    fs.writeFileSync(path.join(reportDir, "report.json"), JSON.stringify(report, null, 2));

    log(
        `\n[e2e] ${report.counts.pass} passed, ${report.counts.fail} failed, ` +
            `${report.warnings.length} warnings, ${Math.round(report.durationMs / 1000)}s`,
    );
    if (report.browserNotes.length) {
        log("[e2e] browser notes:");
        for (const n of report.browserNotes) log(`  - ${n}`);
    }
    log(`[e2e] report: ${path.join(reportDir, "report.json")}`);

    await browser.close();
    await server.stop();
    mockLLM.stop();
    mockFeed.stop();
    mockJev.stop();
    // Chromium profiles grow with every run; this machine's disk is tight.
    fs.rmSync(profileDir, { recursive: true, force: true });
    process.exit(report.ok ? 0 : 1);
}

main().catch((e) => {
    console.error(`[e2e] fatal: ${e.stack || e.message}`);
    process.exit(2);
});
