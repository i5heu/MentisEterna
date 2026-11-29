// Sidebar search: streamed title/tag/semantic sections (embeddings served
// by the mock LLM), keyboard navigation, clear button, mode tokens (.i .t).

import { createNote, selectNoteByTitle } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "search",
    async run(ctx) {
        const { page, u } = ctx;
        const marker = u("needle");
        const title = `searchable ${marker}`;
        const word = `zxqword${u("w")}`;
        await createNote(page, { title, body: `body with the rare token ${word} inside` });

        await ctx.test("typing a title query streams Title matches", async () => {
            await page.click("input.search-input");
            await page.type("input.search-input", `searchable ${marker}`.slice(0, 14));
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".search-section-heading")].some((x) =>
                                x.textContent.includes("Title matches"),
                            ) &&
                            [...document.querySelectorAll(".note-item.search-note-item")].some(
                                (x) => x.textContent.includes(t),
                            ),
                        title,
                    ),
                { msg: "Title matches section/result did not appear", timeout: 20000 },
            );
        });

        await ctx.test("keyboard: arrows highlight, Enter opens the result", async () => {
            await page.click("input.search-input");
            await page.keyboard.press("ArrowDown"); // → section header
            await page.keyboard.press("ArrowDown"); // → first result
            const highlighted = await page.evaluate(() =>
                document.querySelectorAll(".note-item.search-note-item.highlighted, .search-section.highlighted")
                    .length,
            );
            assert(highlighted > 0, "no highlighted entry after ArrowDown");
            await page.keyboard.press("Enter");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        title,
                    ),
                { msg: "Enter did not open the highlighted result" },
            );
        });

        await ctx.test("semantic section appears via embeddings (mock backend)", async () => {
            await page.evaluate(() => {
                const input = document.querySelector("input.search-input");
                input.value = "";
                input.dispatchEvent(new Event("input", { bubbles: true }));
            });
            await page.type("input.search-input", word);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".search-section-heading")].some(
                                (x) => x.textContent.includes("Related notes"),
                            ) &&
                            [...document.querySelectorAll(".note-item.search-note-item")].some(
                                (x) => x.textContent.includes(t),
                            ),
                        title,
                    ),
                { msg: "semantic section did not surface the note", timeout: 30000 },
            );
        });

        await ctx.test("clear button restores the plain note list", async () => {
            await page.click("button.search-clear-btn");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".note-item:not(.search-note-item) .note-title")].some(
                                (x) => x.textContent.trim() === t,
                            ),
                        title,
                    ),
                { msg: "plain note list did not come back after clearing" },
            );
        });

        await ctx.test(".t token switches to tag-only mode summary", async () => {
            await page.type("input.search-input", ".t");
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document
                                .querySelector(".search-filter-summary")
                                ?.textContent.includes("Tag-only search"),
                    ),
                { msg: "tag-only mode summary not shown for .t" },
            );
            await page.click("button.search-clear-btn");
        });

        await ctx.test(".i token opens the note-type picker panel", async () => {
            await page.type("input.search-input", ".i");
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".search-type-panel label.search-type-option")
                            .length > 0,
                    ),
                { msg: "type panel did not open for .i" },
            );
            const hasAll = await page.evaluate(() =>
                [...document.querySelectorAll(".search-type-option")].some(
                    (x) => x.textContent.includes("Recipe"),
                ),
            );
            assert(hasAll, "type panel does not list note types");
            await page.click("button.search-clear-btn");
        });

        // leave the app in a clean state
        await selectNoteByTitle(page, title).catch(() => {});
    },
};
