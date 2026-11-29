// [[note link]] popup: trigger while typing in Monaco, results stream in,
// inserting creates a markdown note link that opens the target.

import { createNote, saveNote, startEdit } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "notelinks",
    async run(ctx) {
        const { page, u } = ctx;
        const target = u("link-target");
        const source = u("link-source");

        const targetId = await createNote(page, {
            title: target,
            body: "the link target body",
        });
        assert(targetId, "target note id not parsed from URL");
        await createNote(page, { title: source, body: "start " });

        await ctx.test("typing [[ opens the link search popup", async () => {
            await startEdit(page);
            await page.waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 });
            await page.click(".body-monaco .monaco-editor");
            await new Promise((r) => setTimeout(r, 400));
            await page.keyboard.type("\nsee [[", { delay: 20 });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const p = document.querySelector(".link-search-popup");
                        return p && p.offsetParent !== null;
                    }),
                { msg: "link search popup did not appear" },
            );
        });

        await ctx.test("query streams results and click inserts a note link", async () => {
            await page.keyboard.type(target.slice(0, 12), { delay: 20 }); // enough of the unique title
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".link-search-item")].some((x) =>
                                x.textContent.includes(t),
                            ),
                        target,
                    ),
                { msg: `link search results do not contain ${target}`, timeout: 20000 },
            );
            await page.evaluate((t) => {
                const item = [...document.querySelectorAll(".link-search-item")].find((x) =>
                    x.textContent.includes(t),
                );
                item.click();
            }, target);
            // popup closes after insert
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const p = document.querySelector(".link-search-popup");
                        return !p || p.offsetParent === null;
                    }),
                { msg: "popup did not close after insert" },
            );
            await saveNote(page);
            const link = await page.evaluate(
                (id) =>
                    document.querySelector(`.body-rendered a[href='/note/${id}']`)?.textContent,
                targetId,
            );
            assert(
                (link || "").includes(target),
                `rendered body lacks note link to target (got ${link})`,
            );
        });

        await ctx.test("clicking the note link navigates to the target", async () => {
            await page.evaluate((id) => {
                document.querySelector(`.body-rendered a[href='/note/${id}']`)?.click();
            }, targetId);
            // The link opens the target either in the thread sidebar or in
            // the main editor — the essential contract is the navigation.
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => {
                            const thread = document.querySelector(".thread-sidebar");
                            if (thread && thread.textContent.includes(t)) return true;
                            const main = document.querySelector("h2.title-display");
                            return main && main.textContent.trim() === t;
                        },
                        target,
                    ),
                { msg: "note link did not navigate to the target", timeout: 15000 },
            );
            // close any thread sidebar the link opened
            await page.keyboard.press("Escape");
            await assertEventually(
                async () => page.evaluate(() => !document.querySelector(".thread-sidebar")),
                { msg: "Escape did not close the thread sidebar" },
            ).catch(() => {});
        });
    },
};
