// Keyboard shortcuts: help modal, search focus, new note, save, edit toggle,
// history toggle, arrow navigation, plain "u" parent jump, Escape contexts.

import { createNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "shortcuts",
    async run(ctx) {
        const { page, u } = ctx;
        const title = u("keys-note");

        await ctx.test("Shift+? opens the shortcuts help modal, Escape closes it", async () => {
            await page.keyboard.down("Shift");
            await page.keyboard.press("?");
            await page.keyboard.up("Shift");
            await page.waitForSelector(".keyboard-shortcuts-modal", { timeout: 10000 });
            const rows = await page.evaluate(
                () => document.querySelectorAll(".keyboard-shortcuts-row").length,
            );
            assert(rows > 5, `help modal lists too few shortcuts (${rows})`);
            await page.keyboard.press("Escape");
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            !document.querySelector(".keyboard-shortcuts-modal") ||
                            document.querySelector(".keyboard-shortcuts-modal").offsetParent === null,
                    ),
                { msg: "Escape did not close the help modal" },
            );
        });

        await ctx.test("Ctrl+/ focuses the search input", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.press("Slash");
            await page.keyboard.up("Control");
            const focused = await page.evaluate(
                () => document.activeElement?.classList.contains("search-input"),
            );
            assert(focused, "search input not focused after Ctrl+/");
            await page.keyboard.press("Escape"); // clear focus context
        });

        await ctx.test("Ctrl+N starts a new draft, Ctrl+S saves it", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyN");
            await page.keyboard.up("Control");
            await page.waitForSelector("input.title-input", { timeout: 15000 });
            await page.type("input.title-input", title);
            await page.waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 });
            await page.click(".body-monaco .monaco-editor");
            await page.keyboard.type("shortcut body", { delay: 5 });
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyS");
            await page.keyboard.up("Control");
            await page.waitForSelector("h2.title-display", { timeout: 20000 });
            const t = await page.evaluate(
                () => document.querySelector("h2.title-display")?.textContent.trim(),
            );
            assert(t === title, `Ctrl+S did not save (title shows ${t})`);
        });

        await ctx.test("Ctrl+E toggles edit mode", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyE");
            await page.keyboard.up("Control");
            await page.waitForSelector("input.title-input", { timeout: 15000 });
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyE");
            await page.keyboard.up("Control");
            await page.waitForSelector("h2.title-display", { timeout: 15000 });
        });

        await ctx.test("Ctrl+H toggles the history section", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyH");
            await page.keyboard.up("Control");
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".chat-history-section")),
                { msg: "history section did not open with Ctrl+H" },
            );
            await page.keyboard.press("Escape");
            await assertEventually(
                async () => page.evaluate(() => !document.querySelector(".chat-history-section")),
                { msg: "Escape did not close the history section" },
            );
        });

        await ctx.test("ArrowDown highlights list entries, Enter opens", async () => {
            await page.click(".search-input");
            await page.keyboard.press("Escape"); // make sure search is cleared
            await page.click(".body-rendered"); // defocus inputs
            await page.keyboard.press("ArrowDown");
            const highlighted = await page.evaluate(
                () => document.querySelectorAll(".note-item.highlighted").length,
            );
            assert(highlighted === 1, `expected one highlighted item, got ${highlighted}`);
            await page.keyboard.press("Enter");
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector("h2.title-display")),
                { msg: "Enter did not open the highlighted note" },
            );
        });

        await ctx.test("plain u jumps to the parent note", async () => {
            const parent = u("keys-parent");
            const child = u("keys-child");
            await createNote(page, { title: parent, body: "parent for the u jump" });
            await page.type("input.composer-title", child);
            await page.type("textarea.composer-textarea", "child for the u jump");
            await page.evaluate(() => {
                document.querySelector("button.composer-send")?.click();
            });
            // open the child via its feed author click (the sidebar list may
            // lag behind composer-created children)
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child")].some((m) =>
                                m.textContent.includes(t),
                            ),
                        child,
                    ),
                { msg: "child not in feed" },
            );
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
                { msg: "child did not open" },
            );
            // defocus any input, then tap u
            await page.click(".body-rendered");
            await page.keyboard.press("u");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        parent,
                    ),
                { msg: "u did not jump to the parent" },
            );
        });
    },
};
