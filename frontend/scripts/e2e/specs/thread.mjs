// Thread sidebar: open from a child's → button, reply inside the thread,
// Ctrl-double-tap brings the thread note to the main view, Escape closes.

import { createNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "thread",
    async run(ctx) {
        const { page, u } = ctx;
        const parent = u("thread-parent");
        const child = u("thread-child");
        const grandchild = u("thread-grandchild");

        await createNote(page, { title: parent, body: "thread parent body" });
        await page.type("input.composer-title", child);
        await page.type("textarea.composer-textarea", "the child we open a thread on");
        await page.evaluate(() => {
            document.querySelector("button.composer-send")?.click();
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
            { msg: "child message did not appear" },
        );

        await ctx.test("→ button on a child opens the thread sidebar", async () => {
            await page.evaluate((t) => {
                const msg = [...document.querySelectorAll(".chat-message-child")].find((m) =>
                    m.textContent.includes(t),
                );
                msg.querySelector("button.btn-thread")?.click();
            }, child);
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".thread-sidebar")),
                { msg: "thread sidebar did not open" },
            );
            const root = await page.evaluate(
                () => document.querySelector(".thread-sidebar .chat-message-root")?.textContent || "",
            );
            assert(root.includes(child), "thread sidebar root is not the child note");
        });

        await ctx.test("thread composer replies inside the thread", async () => {
            await page.type(".thread-composer input.composer-title", grandchild);
            await page.type(".thread-composer textarea.composer-textarea", "reply inside the thread");
            await page.evaluate(() => {
                document
                    .querySelector(".thread-composer button.composer-send")
                    ?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".thread-sidebar .chat-message-child")].some(
                                (m) => m.textContent.includes(t),
                            ),
                        grandchild,
                    ),
                { msg: "thread reply did not appear in the sidebar" },
            );
        });

        await ctx.test("Ctrl-double-tap opens the thread note in the main view", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.up("Control");
            await page.keyboard.down("Control");
            await page.keyboard.up("Control");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        child,
                    ),
                { msg: "double-tap Ctrl did not open the thread note in the main view" },
                10000,
            );
        });

        await ctx.test("Escape closes the thread sidebar", async () => {
            const open = await page.evaluate(() => !!document.querySelector(".thread-sidebar"));
            if (open) {
                await page.keyboard.press("Escape");
            }
            await assertEventually(
                async () => page.evaluate(() => !document.querySelector(".thread-sidebar")),
                { msg: "thread sidebar still open after Escape" },
            );
        });
    },
};
