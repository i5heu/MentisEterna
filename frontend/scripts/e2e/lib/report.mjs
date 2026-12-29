// Test runner + JSON report for the E2E feature suite.
//
// Specs call ctx.test(name, fn) for every case; the runner records
// pass/fail/skip + duration, screenshots failures, and writes report.json.
// Every test and spec runs under a watchdog: a hung await (the classic E2E
// failure mode) becomes a timeout failure instead of stalling the run.

import fs from "node:fs";
import path from "node:path";

export const TEST_WATCHDOG_MS = 240_000;
export const SPEC_WATCHDOG_MS = 600_000;

export function withWatchdog(promise, ms, label) {
    let timer = null;
    const timeout = new Promise(
        (_, reject) => {
            timer = setTimeout(
                () => reject(new Error(`${label} watchdog fired after ${Math.round(ms / 1000)}s`)),
                ms,
            );
        },
    );
    return Promise.race([promise, timeout]).finally(() => clearTimeout(timer));
}

export function makeRunner({ reportDir, label, log = () => {} } = {}) {
    const results = [];
    let currentSpec = "";
    let currentTest = "";
    let currentFn = null;
    const warnings = [];
    const notes = [];
    const startedAt = Date.now();

    return {
        results,
        warnings,
        notes,

        setSpec(name) {
            currentSpec = name;
        },

        get currentTest() {
            return currentTest;
        },
        set currentTest(v) {
            currentTest = v;
        },
        get currentFn() {
            return currentFn;
        },
        set currentFn(v) {
            currentFn = v;
        },

        async test(name, fn, pageOrGetter) {
            currentTest = `${currentSpec} › ${name}`;
            currentFn = fn;
            const t0 = Date.now();
            try {
                await withWatchdog(fn(), TEST_WATCHDOG_MS, `test "${name}"`);
                results.push({ name: currentTest, status: "pass", ms: Date.now() - t0 });
                log(`  ✓ ${name}`);
            } catch (e) {
                const page = typeof pageOrGetter === "function" ? pageOrGetter() : pageOrGetter;
                let shot = null;
                if (page) {
                    try {
                        const file = `fail-${results.length}-${slug(name)}.png`;
                        await page.screenshot({ path: path.join(reportDir, file) });
                        shot = file;
                    } catch {
                        /* page may be gone */
                    }
                }
                results.push({
                    name: currentTest,
                    status: "fail",
                    ms: Date.now() - t0,
                    error: String(e && e.message ? e.message : e),
                    screenshot: shot,
                });
                log(`  ✗ ${name}`);
                log(`      ${e && e.message ? e.message.split("\n")[0] : e}`);
            } finally {
                currentTest = "";
                currentFn = null;
            }
        },

        // Catastrophic spec-level failure (run() itself threw outside ctx.test).
        recordFailure(name, e) {
            results.push({
                name: `${currentSpec} › ${name}`,
                status: "fail",
                ms: 0,
                error: String(e && e.message ? e.message : e),
            });
            log(`  ✗ ${name}: ${e && e.message ? e.message.split("\n")[0] : e}`);
        },

        note(msg) {
            notes.push(msg);
            log(`  note: ${msg}`);
        },

        warn(msg) {
            warnings.push(msg);
            log(`  ⚠ ${msg}`);
        },

        finish({ ok }) {
            const counts = {
                pass: results.filter((r) => r.status === "pass").length,
                fail: results.filter((r) => r.status === "fail").length,
            };
            const report = {
                label,
                ok: ok && counts.fail === 0,
                startedAt: new Date(startedAt).toISOString(),
                durationMs: Date.now() - startedAt,
                counts,
                warnings,
                notes,
                results,
            };
            fs.mkdirSync(reportDir, { recursive: true });
            fs.writeFileSync(path.join(reportDir, "report.json"), JSON.stringify(report, null, 2));
            return report;
        },
    };
}

// Minimal assertions — thrown errors are the runner's failure signal.
export function assert(cond, msg) {
    if (!cond) throw new Error(msg || "assertion failed");
}

export async function assertEventually(fn, { timeout = 10000, interval = 250, msg, dumpSel, page } = {}) {
    const t0 = Date.now();
    let lastErr = null;
    while (Date.now() - t0 < timeout) {
        try {
            const v = await fn();
            if (v) return v;
            lastErr = new Error("condition not met");
        } catch (e) {
            lastErr = e;
        }
        await new Promise((r) => setTimeout(r, interval));
    }
    let extra = "";
    if (dumpSel && page) {
        try {
            const html = await page.evaluate(
                (s) => document.querySelector(s)?.outerHTML?.slice(0, 600) || "(missing)",
                dumpSel,
            );
            extra = `\n[${dumpSel}] ${html}`;
        } catch {
            /* page gone */
        }
    }
    throw new Error((msg || "assertEventually timed out") + `: ${lastErr ? lastErr.message : ""}` + extra);
}

function slug(s) {
    return (
        s
            .toLowerCase()
            .replace(/[^a-z0-9]+/g, "-")
            .replace(/^-|-$/g, "")
            .slice(0, 40) || "case"
    );
}
