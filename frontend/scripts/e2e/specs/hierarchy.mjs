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

        // Regression: noteTypeLabel used to be called without its typeOptions
        // argument from three template call sites (sidebar search results,
        // parent-picker dropdown, [[ link popup). With any non-standard note
        // in the results the find() crashed the ENTIRE NotesView render (the
        // editor header vanished). This case drives all three surfaces with a
        // non-standard target and asserts the pretty type label renders.
        await ctx.test("non-standard search targets render type chips without crashing", async () => {
            const target = u("typed-target");
            await createNote(page, { title: target, type: "example", body: "typed note" });

            // 1. parent picker dropdown (in edit mode on a standard note)
            await selectNoteByTitle(page, parent);
            await startEdit(page);
            await page.click("input.parent-input");
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyA");
            await page.keyboard.up("Control");
            await page.type("input.parent-input", target.slice(0, 14));
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(
                                ".parent-dropdown-item:not(.muted)",
                            ).length > 0,
                    ),
                { msg: "parent dropdown did not list the typed target" },
            );
            const pickerChip = await page.evaluate(() => {
                const item = document.querySelector(
                    ".parent-dropdown-item:not(.muted)",
                );
                return {
                    chip: item?.querySelector(".search-result-type")?.textContent?.trim() ?? null,
                    // the editor header must survive the render:
                    titleInput: !!document.querySelector("input.title-input"),
                };
            });
            assert(pickerChip.titleInput, "editor header vanished (render crash)");
            // The label can be either the static registry label
            // ("Example (Checklist)") or the server manifest's ("Checklist") —
            // fetchAndMergeManifests overwrites registry labels from the
            // backend catalog at startup, and WHICH one a surface shows
            // depends on whether its getTypeOptions() snapshot ran before or
            // after the merge. Either proves the options were passed (the raw
            // id fallback would be "example").
            assert(
                ["Example (Checklist)", "Checklist"].includes(pickerChip.chip),
                `parent picker type chip wrong: ${pickerChip.chip}`,
            );

            // 2. sidebar search results (same chip component, main list).
            // Leave edit mode via the Ctrl+E toggle (no Cancel button exists).
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyE");
            await page.keyboard.up("Control");
            // default sidebar search filters to standard notes only — the
            // ".a" token includes all note types.
            const search = await page.$("input.search-input");
            await search.type(`.a ${target.slice(0, 14)}`);
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".note-item .search-result-type")].some(
                                (c) => c.offsetParent !== null,
                            ),
                    ),
                { msg: "sidebar search did not render a type chip" },
            );
            const searchChipOk = await page.evaluate(
                (t) =>
                    [...document.querySelectorAll(".note-item .search-result-type")]
                        .filter((c) => c.offsetParent !== null)
                        .some(
                            (c) =>
                                ["Example (Checklist)", "Checklist"].includes(
                                    c.textContent.trim(),
                                ) && c.closest(".note-item")?.textContent.includes(t),
                        ),
                target,
            );
            assert(searchChipOk, "sidebar search type chip/label mismatch");
            await page.evaluate(() => {
                const i = document.querySelector("input.search-input");
                i.value = "";
                i.dispatchEvent(new Event("input", { bubbles: true }));
            });

            // 3. [[ link popup over the body editor
            await selectNoteByTitle(page, parent);
            await startEdit(page);
            await page.waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 });
            await page.click(".body-monaco .monaco-editor");
            await new Promise((r) => setTimeout(r, 400));
            await page.keyboard.type(`\nsee [[`, { delay: 20 });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const p = document.querySelector(".link-search-popup");
                        return p && p.offsetParent !== null;
                    }),
                { msg: "link search popup did not appear" },
            );
            await page.keyboard.type(target.slice(0, 10), { delay: 20 });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".link-search-popup .link-search-item")]
                                .some((x) => x.textContent.includes(t)),
                        target,
                    ),
                { msg: "link popup did not list the typed target" },
            );
            const popupChip = await page.evaluate(() => ({
                chip: document
                    .querySelector(".link-search-popup .search-result-type")
                    ?.textContent?.trim() ?? null,
                titleInput: !!document.querySelector("input.title-input"),
            }));
            assert(popupChip.titleInput, "editor header vanished in link popup (render crash)");
            assert(
                ["Example (Checklist)", "Checklist"].includes(popupChip.chip),
                `link popup type chip wrong: ${popupChip.chip}`,
            );
            await page.keyboard.press("Escape");
        });
    },
};
