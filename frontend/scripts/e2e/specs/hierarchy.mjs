// Note hierarchy: quick-reply composer creates a child, breadcrumbs, parent
// picker (search, select, clear), "+ Child" button.

import { createNote, saveNote, selectNoteByTitle, startEdit } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "hierarchy",
    async run(ctx) {
        const { page, u } = ctx;
        const parent = u("parent");
        const child = u("child");

        await createNote(page, { title: parent, body: "parent body" });

        await ctx.test("quick-reply composer creates a child note", async () => {
            await page.type("input.composer-title", child);
            await page.type("textarea.composer-textarea", "child body via composer");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button.composer-send")].find(
                    (x) => x.textContent.trim() === "Send",
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child")].some((m) =>
                                m.textContent.includes(t),
                            ),
                        child,
                    ),
                { msg: "child message did not appear in the feed" },
            );
            // composer clears after send
            const val = await page.evaluate(
                () => document.querySelector("textarea.composer-textarea")?.value,
            );
            assert(val === "", "composer textarea did not clear");
        });

        await ctx.test("child opens and shows the parent breadcrumb", async () => {
            // open the child via its feed author click (the sidebar list may
            // lag behind composer-created children)
            await page.evaluate((t) => {
                const msg = [...document.querySelectorAll(".chat-message-child")].find((m) =>
                    m.textContent.includes(t),
                );
                msg.querySelector("span.message-author.clickable")?.click();
            }, child);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        child,
                    ),
                { msg: "child did not open from the feed" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            // ancestor segments render with a trailing
                            // colon inside the segment's text
                            [...document.querySelectorAll(".breadcrumb-trail .breadcrumb-seg")].some(
                                (x) => x.textContent.replace(/[:\s]+$/g, "").trim() === t,
                            ),
                        parent,
                    ),
                { msg: `breadcrumb does not contain parent ${parent}`, timeout: 20000 },
            );
        });

        await ctx.test("parent picker is prefilled and can clear the parent", async () => {
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            (document.querySelector("input.parent-input")?.value || "").includes(t),
                        parent,
                    ),
                { msg: "parent input not prefilled with parent title", timeout: 20000 },
            );
            await page.click("button.parent-clear-btn");
            await saveNote(page);
            // the breadcrumb keeps the note's own segment — the PARENT
            // segment must be gone
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            ![...document.querySelectorAll(".breadcrumb-trail .breadcrumb-seg")].some(
                                (x) => x.textContent.replace(/[:\s]+$/g, "").trim() === t,
                            ),
                        parent,
                    ),
                { msg: "parent segment still in the breadcrumb after clearing" },
            );
        });

        await ctx.test("parent picker search lists and selects a note", async () => {
            const target = u("parent-target");
            await createNote(page, { title: target, body: "target body" });
            // After the previous test cleared the child's parent, the child
            // is a ROOT note — reachable from the sidebar list directly.
            await selectNoteByTitle(page, child);
            await startEdit(page);
            await page.click("input.parent-input");
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyA");
            await page.keyboard.up("Control");
            await page.type("input.parent-input", target.slice(0, 14));
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".parent-dropdown-item:not(.muted)").length > 0,
                    ),
                { msg: "parent dropdown did not list results" },
            );
            await page.evaluate(() => {
                const item = document.querySelector(".parent-dropdown-item:not(.muted)");
                item.click();
            });
            await saveNote(page);
            const crumbs = await page.evaluate(() =>
                [...document.querySelectorAll(".breadcrumb-trail .breadcrumb-seg")].map((x) =>
                    x.textContent.replace(/[:\s]+$/g, "").trim(),
                ),
            );
            assert(
                crumbs.some((c) => c === target),
                `breadcrumb does not contain new parent ${target}: ${crumbs}`,
            );
        });

        await ctx.test("+ Child button creates a child draft under the selected note", async () => {
            await selectNoteByTitle(page, parent);
            const grandchild = u("grandchild");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "+ Child",
                );
                b.click();
            });
            await page.waitForSelector("input.title-input", { timeout: 15000 });
            await page.click("input.title-input");
            await page.type("input.title-input", grandchild);
            await page.waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 });
            await page.click(".body-monaco .monaco-editor");
            await page.keyboard.type("grandchild body", { delay: 5 });
            await saveNote(page);
            await selectNoteByTitle(page, parent);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child")].some((m) =>
                                m.textContent.includes(t),
                            ),
                        grandchild,
                    ),
                { msg: "grandchild not visible in parent feed" },
            );
        });
    },
};
