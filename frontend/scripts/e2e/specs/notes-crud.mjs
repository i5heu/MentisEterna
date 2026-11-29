// Core note CRUD: create (draft → Save), edit body, rename, pin, privacy,
// delete — all through the real UI.

import { saveNote, setMonacoBody, startEdit } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "notes-crud",
    async run(ctx) {
        const { page, u } = ctx;
        const title = u("crud-note");
        let currentTitle = title;

        await ctx.test("new draft starts in edit mode with Save enabled", async () => {
            await page.click(".new-btn");
            await page.waitForSelector(".editor-pane", { timeout: 15000 });
            await page.waitForSelector("input.title-input");
            await page.waitForSelector(".body-monaco", { timeout: 15000 });
            const enabled = await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "Save",
                );
                return b && !b.disabled;
            });
            assert(enabled, "Save should be enabled on a fresh draft (draft starts dirty)");
        });

        await ctx.test("typed draft saves and lands in the sidebar list", async () => {
            await page.click("input.title-input");
            await page.type("input.title-input", title);
            await page.click(".body-monaco");
            await page.keyboard.type("crud body alpha");
            await saveNote(page);
            const inList = await page.evaluate(
                (t) =>
                    [...document.querySelectorAll(".note-item .note-title")].some(
                        (x) => x.textContent.trim() === t,
                    ),
                title,
            );
            assert(inList, `saved note not in sidebar: ${title}`);
            const rendered =
                (await page.evaluate(() => document.querySelector(".body-rendered")?.textContent)) ||
                "";
            assert(rendered.includes("crud body alpha"), "view mode does not show the body");
        });

        await ctx.test("body edit round-trips through Monaco", async () => {
            await startEdit(page);
            await setMonacoBody(page, "crud body beta");
            await saveNote(page);
            const rendered =
                (await page.evaluate(() => document.querySelector(".body-rendered")?.textContent)) ||
                "";
            assert(rendered.includes("crud body beta"), "edited body not rendered");
        });

        await ctx.test("rename through the title input", async () => {
            const newTitle = u("crud-renamed");
            await startEdit(page);
            await page.click("input.title-input");
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyA");
            await page.keyboard.up("Control");
            await page.type("input.title-input", newTitle);
            await saveNote(page);
            const shown = await page.evaluate(
                () => document.querySelector("h2.title-display")?.textContent.trim(),
            );
            assert(shown === newTitle, `title display shows ${shown}`);
            const inList = await page.evaluate(
                (t) =>
                    [...document.querySelectorAll(".note-item .note-title")].some(
                        (x) => x.textContent.trim() === t,
                    ),
                newTitle,
            );
            assert(inList, "renamed note missing from sidebar");
            currentTitle = newTitle;
        });

        await ctx.test("pin toggles the pinned class and list badge", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button.pin-editor-btn")].find(
                    (x) => x.textContent.includes("📌"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll("button.pin-editor-btn")].some(
                                (x) => x.textContent.includes("📌") && x.classList.contains("pinned"),
                            ),
                    ),
                { msg: "pin button did not get the pinned class" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        document.querySelectorAll(".note-item.active .pin-indicator").length > 0,
                    ),
                { msg: "list item did not show the 📌 badge" },
            );
        });

        await ctx.test("privacy lock toggles the 🔒 badge", async () => {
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
                            [...document.querySelectorAll("button.pin-editor-btn")].some(
                                (x) => x.textContent.includes("🔒") && x.classList.contains("high-private"),
                            ),
                    ),
                { msg: "privacy button did not get the high-private class" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(
                                ".note-item.active .pin-indicator.private-lock",
                            ).length > 0,
                    ),
                { msg: "list item did not show the 🔒 badge" },
            );
        });

        await ctx.test("delete modal confirms and clears the selection", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "Delete",
                );
                b.click();
            });
            await page.waitForSelector("div.modal", { timeout: 10000 });
            const modalText =
                (await page.evaluate(() => document.querySelector("div.modal")?.textContent)) || "";
            assert(modalText.includes(currentTitle), "delete modal did not name the note");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("div.modal button")].find(
                    (x) => x.textContent.trim() === "Delete",
                );
                b.click();
            });
            await page.waitForSelector(".no-selection", { timeout: 15000 });
            const stillThere = await page.evaluate(
                (t) =>
                    [...document.querySelectorAll(".note-item .note-title")].some(
                        (x) => x.textContent.trim() === t,
                    ),
                currentTitle,
            );
            assert(!stillThere, "deleted note still in the list");
        });
    },
};
