// Manual tags (add/remove chips), inline history (versions + restore),
// privacy toggle indicator, auto tags via the mock LLM.

import { createNote, saveNote, setMonacoBody, startEdit, monacoText } from "../lib/app.mjs";
import { assertEventually } from "../lib/report.mjs";

export default {
    name: "tags-history-privacy",
    async run(ctx) {
        const { page, u } = ctx;
        const title = u("tag-note");
        const tag = u("e2etag");

        await createNote(page, { title, body: "body version one" });

        await ctx.test("manual tag adds a chip, remove deletes it", async () => {
            await startEdit(page);
            await page.click("input.tag-input");
            await page.type("input.tag-input", tag);
            await page.keyboard.press("Enter");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".tag-list:not(.auto-tag-list) .tag-chip")].some(
                                (x) => x.textContent.includes(t),
                            ),
                        tag,
                    ),
                { msg: "tag chip did not appear" },
            );
            await saveNote(page);
            // chip persisted after save; now remove it
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".tag-list:not(.auto-tag-list) .tag-chip")].some(
                                (x) => x.textContent.includes(t),
                            ),
                        tag,
                    ),
                { msg: "tag chip not present after save" },
            );
            await page.evaluate((t) => {
                const chips = [...document.querySelectorAll(".tag-chip")].filter((x) =>
                    x.textContent.includes(t),
                );
                chips[0].querySelector("button.tag-remove")?.click();
            }, tag);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            ![...document.querySelectorAll(".tag-chip")].some((x) =>
                                x.textContent.includes(t),
                            ),
                        tag,
                    ),
                { msg: "tag chip did not disappear after remove" },
            );
            await saveNote(page);
        });

        await ctx.test("history lists versions and restore loads an old body", async () => {
            // create a second version
            await startEdit(page);
            await setMonacoBody(page, "body version two");
            await saveNote(page);
            // open history FROM EDIT MODE: restore only sets editBody/dirty —
            // the Monaco editor (the thing we verify against) is mounted in
            // edit mode alone
            await startEdit(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "History",
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".history-entry").length >= 2),
                { msg: "history did not show at least 2 entries" },
            );
            // restore the entry whose preview holds the FIRST version
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const entry = [...document.querySelectorAll(".history-entry")].find(
                            (x) => x.textContent.includes("body version one"),
                        );
                        if (!entry) return false;
                        entry.click();
                        return true;
                    }),
                { msg: "no history entry for version one" },
            );
            await assertEventually(
                async () => (await monacoText(page)).includes("body version one"),
                { msg: "restored body not loaded into the editor", timeout: 20000 },
            );
            // the restore dirtied the note — save it back
            await saveNote(page);
        });

        await ctx.test("auto tags refresh via LLM produces mock tags", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".auto-tag-refresh-btn")].find(
                            (x) => x.textContent.trim() === "Refresh",
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "auto-tag Refresh button not clickable", timeout: 20000 },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        [...document.querySelectorAll(".auto-tag-chip")].some((x) =>
                            x.textContent.includes("mock-tag"),
                        ),
                    ),
                { msg: "mock auto tags did not appear", timeout: 30000 },
            );
        });

        await ctx.test("privacy lock shows the 🔒 badge in the list", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button.pin-editor-btn")].find(
                    (x) => x.textContent.includes("🔒"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(".note-item.active .pin-indicator.private-lock")
                                .length > 0,
                    ),
                { msg: "🔒 badge not visible in the list" },
            );
        });
    },
};
