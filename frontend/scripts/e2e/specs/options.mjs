// OptionsView: all sections render, Server Stats rows, Job Queue chips +
// definitions table, AI API status against the mock (VSS available, services
// OK), backup enqueue message, deterministic leftovers cleanup, back button.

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
    },
};
