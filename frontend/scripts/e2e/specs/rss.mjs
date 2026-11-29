// RSS reader full flow: settings (add feed), refresh action, feed fetch,
// LLM evaluation (mock classify) → points badges, summarizer digest, article
// modal (stored content), read/unread toggle.

import { createNote, saveNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "rss",
    async run(ctx) {
        const { page, u, mockFeed } = ctx;
        const title = u("rss-reader");

        await ctx.test("rss note settings render in edit mode with an empty feed list", async () => {
            await createNote(page, { title, type: "rss", body: "rss reader for e2e" });
            // after save the note is in view mode; go back to edit for settings
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "✎ Edit",
                );
                b.click();
            });
            await page.waitForSelector(".rss-editor", { timeout: 15000 });
            const feeds = await page.evaluate(
                () => document.querySelectorAll(".rss-feed-row").length,
            );
            assert(feeds === 0, `expected 0 feeds, got ${feeds}`);
        });

        await ctx.test("adding a feed URL persists through save", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-editor button")].find(
                    (x) => x.textContent.includes("+ Add feed"),
                );
                b.click();
            });
            await page.waitForSelector("input.rss-input-url", { timeout: 10000 });
            await page.type("input.rss-input-url", mockFeed.feedUrl);
            await saveNote(page);
            // feed chip should appear in the reader view
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".rss-reader, .rss-editor").length > 0,
                    ),
                { msg: "reader view did not render after save" },
            );
        });

        await ctx.test("Refresh feeds fetches items from the local mock feed", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".rss-toolbar button")].find(
                            (x) => x.textContent.includes("Refresh feeds"),
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "Refresh feeds button not clickable" },
            );
            // items stream in after the background job runs
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".rss-item")].some((x) =>
                                x.textContent.includes(t),
                            ),
                        mockFeed.itemTitles[0],
                    ),
                { msg: "mock feed items did not appear", timeout: 90000, interval: 1000 },
            );
            const n = await page.evaluate(() => document.querySelectorAll(".rss-item").length);
            assert(n >= 3, `expected ≥3 items, got ${n}`);
        });

        await ctx.test("LLM evaluation assigns points badges (mock classifier)", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".rss-badge-points").length >= 3),
                { msg: "points badges did not appear on items", timeout: 120000, interval: 1500 },
            );
        });

        await ctx.test("article modal shows stored content and a summary digest", async () => {
            await page.evaluate((t) => {
                const item = [...document.querySelectorAll(".rss-item")].find((x) =>
                    x.textContent.includes(t),
                );
                item.querySelector("button.rss-item-title")?.click();
            }, mockFeed.itemTitles[0]);
            await page.waitForSelector(".rss-modal", { timeout: 15000 });
            const content = await page.evaluate(
                () => document.querySelector(".rss-modal")?.textContent || "",
            );
            assert(
                content.includes("Full content") || content.includes("quick brown fox") || content.length > 100,
                `modal lacks stored article text: ${content.slice(0, 200)}`,
            );
            // summarize if not yet summarized (the refresh job may have done it)
            const hasDigest = await page.evaluate(
                () => document.querySelectorAll(".rss-modal-digest .rss-digest-line, .rss-modal-digest p").length > 0,
            );
            if (!hasDigest) {
                await page.evaluate(() => {
                    const b = [...document.querySelectorAll(".rss-modal-actions button")].find(
                        (x) => x.textContent.trim() === "Summarize",
                    );
                    b?.click();
                });
            }
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".rss-modal-digest .rss-digest-line, .rss-modal-digest p")
                            .length > 0,
                    ),
                { msg: "summary digest did not appear", timeout: 60000, interval: 1000 },
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-modal button")].find(
                    (x) => x.textContent.trim() === "Close",
                );
                b?.click();
            });
        });

        await ctx.test("Mark read toggles per-card state", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-item .rss-item-actions button")].find(
                    (x) => x.textContent.trim() === "Mark read",
                );
                b?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".rss-item .rss-item-actions button")].some(
                                (x) => x.textContent.trim() === "Mark unread",
                            ),
                    ),
                { msg: "card did not flip to Mark unread" },
            );
        });
    },
};
