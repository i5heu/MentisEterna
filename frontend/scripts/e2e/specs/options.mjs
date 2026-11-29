// OptionsView: all sections render, Server Stats rows, Job Queue chips +
// definitions table, AI API status against the mock (VSS available, services
// OK), backup enqueue message, deterministic leftovers cleanup, back button.
// Appended: Re-Index & Maintenance actions (mock-backed reindex/auto-tags
// success messages, OCR/STT/S3 not-configured 503 errors surfaced inline) and
// the Authentication passkey error contract (see the case comment for why the
// passkey success path cannot run against this harness).

import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "options",
    async run(ctx) {
        const { page } = ctx;

        await ctx.test("⚙ opens OptionsView with all sections", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("⚙"),
                );
                b.click();
            });
            await page.waitForSelector(".options-wrap", { timeout: 15000 });
            const headings = await page.evaluate(() =>
                [...document.querySelectorAll(".options-section h2.section-title")].map(
                    (x) => x.textContent.trim(),
                ),
            );
            for (const want of [
                "Server Stats",
                "Job Queue",
                "Devices & Teleport",
                "Printer Connection",
                "AI API Connection",
                "Database Backup",
                "Authentication",
            ]) {
                assert(headings.includes(want), `section missing: ${want} (${headings})`);
            }
        });

        await ctx.test("Server Stats shows note totals", async () => {
            const rows = await page.evaluate(() =>
                [...document.querySelectorAll(".status-block .status-label")].map(
                    (x) => x.textContent.trim(),
                ),
            );
            assert(rows.includes("Total Notes"), `Total Notes row missing: ${rows}`);
            const total = await page.evaluate(() => {
                const labels = [...document.querySelectorAll(".status-block .status-row")];
                const row = labels.find((x) => x.textContent.includes("Total Notes"));
                return row ? row.querySelector(".status-value")?.textContent : null;
            });
            assert(total && total !== "N/A", `Total Notes value wrong: ${total}`);
        });

        await ctx.test("Job Queue renders worker chips and the definitions table", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".stat-chip").length > 0),
                {
                    msg: "job stats chips did not render",
                    timeout: 30000,
                    dumpSel: ".job-queue-embed",
                    page,
                },
            );
            const chips = await page.evaluate(() =>
                [...document.querySelectorAll(".stat-chip")].map((x) => x.textContent.trim()),
            );
            assert(
                chips.some((c) => c.includes("Workers")),
                `worker chip missing: ${chips}`,
            );
            const defs = await page.evaluate(() => document.querySelectorAll("table.job-defs tr").length);
            assert(defs > 2, `job definitions table too small (${defs})`);
        });

        await ctx.test("AI API status reports the mock backend healthy", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Test Connection"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".status-block")].some(
                                (blk) =>
                                    blk.textContent.includes("VSS (Vector Search)") &&
                                    blk.querySelector(".status-badge.status-ok")?.textContent.includes("Available"),
                            ),
                    ),
                { msg: "VSS availability badge not OK", timeout: 30000 },
            );
            const badges = await page.evaluate(() =>
                [...document.querySelectorAll(".status-badge.status-ok")].map((x) =>
                    x.textContent.trim(),
                ),
            );
            assert(
                badges.includes("OK"),
                `service OK badges missing (mock should answer): ${badges}`,
            );
        });

        await ctx.test("printer check reports Not Connected", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Check Connection"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".status-badge.status-err")].some((x) =>
                                x.textContent.includes("Not Connected"),
                            ),
                    ),
                { msg: "printer status badge not 'Not Connected'", timeout: 30000 },
            );
        });

        await ctx.test("Create Backup Now reports an outcome (not configured here)", async () => {
            // The test server has no S3 endpoints, so the backup service is
            // nil: the button must still run its busy contract and surface
            // the server's not-configured error inline.
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Create Backup Now"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const btn = [...document.querySelectorAll(".options-wrap button")].find(
                            (x) => x.textContent.includes("Create Backup Now"),
                        );
                        const section = btn?.closest("section.options-section");
                        if (!section) return false;
                        const msg = section.querySelector("p.msg-ok, p.msg-error");
                        return msg && msg.textContent.trim().length > 0;
                    }),
                { msg: "backup button reported no outcome", timeout: 30000 },
            );
            const settled = await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Create Backup Now"),
                );
                return b && !b.disabled;
            });
            assert(settled, "backup button stuck busy");
        });

        await ctx.test("Delete Search Leftovers reports a clean DB", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Delete Search Leftovers"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll("p.msg-ok")].some((x) =>
                                x.textContent.includes("everything is clean"),
                            ),
                    ),
                { msg: "leftovers cleanup message missing", timeout: 30000 },
            );
        });

        await ctx.test("← Back to Notes returns to the notes view", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find(
                    (x) => x.textContent.includes("Back to Notes"),
                );
                b.click();
            });
            await page.waitForSelector(".layout", { timeout: 15000 });
            const gone = await page.evaluate(() => !document.querySelector(".options-wrap"));
            assert(gone, "options view still rendered");
        });

        // ---- Re-Index & Maintenance -----------------------------------------

        // Re-open Options for the appended cases (the case above navigated
        // back to the notes view). Tolerates already being there so a failure
        // in the back-button case cannot wedge the rest of the spec.
        async function openOptions() {
            const inOptions = await page.evaluate(() => !!document.querySelector(".options-wrap"));
            if (inOptions) return;
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find((x) =>
                    x.textContent.includes("⚙"),
                );
                b.click();
            });
            await page.waitForSelector(".options-wrap", { timeout: 15000 });
        }

        // Click the button inside the Re-Index & Maintenance card whose <h3>
        // matches h3Title (the OCR and STT cards carry identically-labelled
        // "Re-Index Missing" buttons, so the card scope is required).
        async function clickCardButton(h3Title, buttonText) {
            const clicked = await page.evaluate(
                (h3t, bt) => {
                    const card = [...document.querySelectorAll(".reindex-card")].find(
                        (c) => c.querySelector("h3")?.textContent.trim() === h3t,
                    );
                    if (!card) return false;
                    const b = [...card.querySelectorAll("button")].find((x) =>
                        x.textContent.includes(bt),
                    );
                    if (!b || b.disabled) return false;
                    b.click();
                    return true;
                },
                h3Title, buttonText,
            );
            if (!clicked) throw new Error(`card button not clickable: ${h3Title} / ${buttonText}`);
        }

        // The card's status line (rendered only once the action reported).
        async function cardStatus(h3Title) {
            return page.evaluate((h3t) => {
                const card = [...document.querySelectorAll(".reindex-card")].find(
                    (c) => c.querySelector("h3")?.textContent.trim() === h3t,
                );
                const status = card?.querySelector(".reindex-card-status");
                return {
                    ok: status?.querySelector("p.msg-ok")?.textContent.trim() || "",
                    err: status?.querySelector("p.msg-error")?.textContent.trim() || "",
                };
            }, h3Title);
        }

        await ctx.test("Re-Index All Notes reports the enqueue outcome (mock embedder)", async () => {
            await openOptions();
            // VSS + the mock embedder are configured, so the endpoint answers
            // 202 with "Enqueued N reindex jobs…" — the count is whatever is
            // missing chunks at this point (notes are auto-embedded on save,
            // so 0 is the common case; both prove the success path).
            await clickCardButton("Re-Index Notes", "Re-Index All Notes");
            await assertEventually(
                async () => (await cardStatus("Re-Index Notes")).ok.includes("Enqueued"),
                { msg: "Re-Index Notes did not report the enqueued-jobs success" },
            );
            const okMsg = (await cardStatus("Re-Index Notes")).ok;
            assert(
                /Enqueued \d+ reindex jobs/.test(okMsg),
                `unexpected reindex success message: ${okMsg}`,
            );
            const settled = await page.evaluate(() => {
                const card = [...document.querySelectorAll(".reindex-card")].find(
                    (c) => c.querySelector("h3")?.textContent.trim() === "Re-Index Notes",
                );
                const b = [...card.querySelectorAll("button")].find((x) =>
                    x.textContent.includes("Re-Index All Notes"),
                );
                return b && !b.disabled;
            });
            assert(settled, "Re-Index All Notes stuck busy");
        });

        await ctx.test("Refresh All Auto Tags enqueues the refresh (mock chat)", async () => {
            // The mock answers the auto-tag prompt, so the endpoint answers
            // 202 with its fixed enqueue message.
            await clickCardButton("Refresh All Auto Tags", "Refresh All Auto Tags");
            await assertEventually(
                async () =>
                    (await cardStatus("Refresh All Auto Tags")).ok.includes(
                        "Auto-tag refresh enqueued",
                    ),
                { msg: "Refresh All Auto Tags did not report the enqueue" },
            );
        });

        await ctx.test("Re-Index OCR and STT surface the not-configured 503 errors", async () => {
            // No OCR/STT backends are configured on the test server: both
            // endpoints answer 503 {"error": "… not configured"} and the raw
            // payload must land in the owning card's inline error line.
            await clickCardButton("Re-Index OCR", "Re-Index Missing");
            await assertEventually(
                async () =>
                    (await cardStatus("Re-Index OCR")).err.includes("OCR service not configured"),
                { msg: "OCR card did not surface the not-configured error" },
            );
            await clickCardButton("Re-Index STT", "Re-Index Missing");
            await assertEventually(
                async () =>
                    (await cardStatus("Re-Index STT")).err.includes("STT service not configured"),
                { msg: "STT card did not surface the not-configured error" },
            );
        });

        await ctx.test("Delete Unknown S3 Files surfaces the not-configured 503 error", async () => {
            // No media endpoints are configured: /maintenance/delete-unknown-s3-files
            // answers 503 {"error": "Media not enabled…"} — shown inline in
            // the section (not a reindex card).
            await page.evaluate(() => {
                const sec = [...document.querySelectorAll(".options-section")].find((s) =>
                    s
                        .querySelector("h2.section-title")
                        ?.textContent.trim()
                        .includes("Remove Orphaned S3 Objects"),
                );
                const b = [...sec.querySelectorAll("button")].find((x) =>
                    x.textContent.includes("Delete Unknown S3 Files"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const sec = [...document.querySelectorAll(".options-section")].find((s) =>
                            s
                                .querySelector("h2.section-title")
                                ?.textContent.trim()
                                .includes("Remove Orphaned S3 Objects"),
                        );
                        const msg = sec?.querySelector("p.msg-error");
                        return Boolean(msg && msg.textContent.includes("Media not enabled"));
                    }),
                { msg: "S3 cleanup did not surface the not-configured error" },
            );
        });

        // ---- Authentication ---------------------------------------------------

        await ctx.test("Register Passkey surfaces the WebAuthn rejection inline", async () => {
            // The full passkey flow (register → passkey listed → passkey-only
            // login) cannot run in this harness: the server serves the app
            // on an IP-literal origin (http://127.0.0.1:<port>) and derives
            // its WebAuthn RP ID from that host ("127.0.0.1"). The WebAuthn
            // spec forbids IP-address RP IDs — Chromium rejects every
            // navigator.credentials.create()/get() from this origin with
            // SecurityError "This is an invalid domain." before any
            // authenticator (virtual or real) is consulted. A control probe
            // against the same server via http://localhost:<port> confirmed
            // headless WebAuthn + the CDP virtual authenticator work fine
            // from a domain origin; only the IP origin/RP ID blocks it.
            // Until the runner serves the app from a domain host, pin the
            // error contract instead: the action reports the browser's
            // rejection inline, the button recovers, and no success message
            // is shown. (If this case ever fails, WebAuthn started working
            // in this environment — replace it with the real register +
            // passkey-login cases.)
            const cdp = await page.createCDPSession();
            await cdp.send("WebAuthn.enable");
            // The virtual authenticator makes the rejection immediate and
            // deterministic (without one the request hangs until Chrome's
            // own no-authenticator timeout). Params must be nested under
            // "options" — puppeteer 25 + Chromium 156 reject the flat form.
            await cdp.send("WebAuthn.addVirtualAuthenticator", {
                options: {
                    protocol: "ctap2",
                    transport: "internal",
                    hasResidentKey: true,
                    hasUserVerification: true,
                    isUserVerified: true,
                },
            });
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find((x) =>
                    x.textContent.includes("Register Passkey"),
                );
                b.click();
            });
            await assertEventually(
                async () => {
                    const r = await page.evaluate(() => {
                        const sec = [...document.querySelectorAll(".options-section")].find((s) =>
                            s.querySelector("h2.section-title")?.textContent.trim() ===
                            "Authentication",
                        );
                        return {
                            err: sec?.querySelector("p.msg-error")?.textContent.trim() || "",
                            ok: sec?.querySelector("p.msg-ok")?.textContent.trim() || "",
                        };
                    });
                    return r.err.length > 0 && !r.ok;
                },
                { msg: "passkey registration did not surface an inline error" },
            );
            const settled = await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find((x) =>
                    x.textContent.includes("Register Passkey"),
                );
                return b && !b.disabled;
            });
            assert(settled, "Register Passkey stuck busy");
        });

        // The QR scanner's <video> used to be hard-coded display:none — the
        // camera stream played into a hidden element, so the user scanned
        // blind for up to 30 s with no preview (regression case). Chromium
        // is launched with fake-media flags (browser.mjs), so getUserMedia
        // auto-grants and produces synthetic frames.
        await ctx.test("Scan QR shows a live camera preview while scanning", async () => {
            const clicked = await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find((x) =>
                    x.textContent.includes("Scan QR"),
                );
                if (!b || b.disabled) return false;
                b.click();
                return true;
            });
            assert(clicked, "Scan QR button not found/disabled");
            await page.waitForSelector(".scan-video", { timeout: 10000 });
            await assertEventually(
                () =>
                    page.evaluate(() => {
                        const v = document.querySelector(".scan-video");
                        return (
                            v &&
                            v.offsetParent !== null &&
                            v.readyState >= 2 &&
                            v.videoWidth > 0
                        );
                    }),
                {
                    msg: "camera preview never became visible with live frames",
                    timeout: 15000,
                },
            );
            const hint = await page.evaluate(() => {
                const el = document.querySelector(".scan-hint");
                return el && el.offsetParent !== null;
            });
            assert(hint, "scan hint is not visible while scanning");
            // End the scan deterministically: stopping the stream's tracks
            // makes the video end, the scanner returns null, and the UI
            // surfaces "No QR code found." without waiting out the 30 s.
            await page.evaluate(() => {
                const v = document.querySelector(".scan-video");
                v?.srcObject?.getTracks().forEach((t) => t.stop());
            });
            await assertEventually(
                () =>
                    page.evaluate(() => {
                        const el = [...document.querySelectorAll(".options-wrap p")].find((x) =>
                            x.textContent.includes("No QR code found"),
                        );
                        return el && el.offsetParent !== null;
                    }),
                { msg: "scan did not settle after the stream ended", timeout: 10000 },
            );
            const previewHidden = await page.evaluate(() => {
                const v = document.querySelector(".scan-video");
                return !v || v.offsetParent === null;
            });
            assert(previewHidden, "camera preview must hide again after the scan");
        });
    },
};
