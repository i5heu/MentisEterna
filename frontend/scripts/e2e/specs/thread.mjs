// Thread sidebar: open from a child's → button, reply inside the thread,
// Ctrl-double-tap brings the thread note to the main view, Escape closes.

import { createNote, saveNote, startEdit } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

async function setEditorValue(page, selector, value) {
    await page.evaluate((sel, val) => {
        const el = document.querySelector(sel);
        if (!el) throw new Error(`missing editor field: ${sel}`);
        el.value = val;
        el.dispatchEvent(new Event("input", { bubbles: true }));
    }, selector, value);
}

async function openRootInlineEditor(page) {
    await page.click(".thread-sidebar .chat-message-root .thread-edit-button");
    await page.waitForSelector(
        ".thread-sidebar .chat-message-root .thread-inline-editor",
    );
}

async function pressModS(page) {
    await page.keyboard.down("Control");
    await page.keyboard.press("s");
    await page.keyboard.up("Control");
}

export default {
    name: "thread",
    async run(ctx) {
        const { page, u } = ctx;
        const parent = u("thread-parent");
        const child = u("thread-child");
        const grandchild = u("thread-grandchild");
        const editedChild = `${child}-edited`;
        const editedGrandchild = `${grandchild}-edited`;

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

        await ctx.test("root note saves an inline title/body edit", async () => {
            await page.click(".thread-sidebar .chat-message-root .thread-edit-button");
            await page.waitForSelector(".thread-sidebar .chat-message-root .thread-inline-editor");
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-root .thread-edit-title",
                editedChild,
            );
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-root .thread-edit-body",
                "edited root body",
            );
            await page.click(
                ".thread-sidebar .chat-message-root .thread-inline-editor .btn-primary",
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) => {
                            const root = document.querySelector(
                                ".thread-sidebar .chat-message-root",
                            );
                            return (
                                root?.textContent.includes(title) &&
                                root?.textContent.includes("edited root body") &&
                                !root?.querySelector(".thread-inline-editor")
                            );
                        },
                        editedChild,
                    ),
                { msg: "root inline edit did not save" },
            );
        });

        await ctx.test("child note saves an inline title/body edit", async () => {
            await page.evaluate((title) => {
                const message = [...document.querySelectorAll(
                    ".thread-sidebar .chat-message-child",
                )].find((m) => m.textContent.includes(title));
                message?.querySelector(".thread-edit-button")?.click();
            }, grandchild);
            await page.waitForSelector(".thread-sidebar .chat-message-child .thread-inline-editor");
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-child .thread-edit-title",
                editedGrandchild,
            );
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-child .thread-edit-body",
                "edited child body",
            );
            await page.click(
                ".thread-sidebar .chat-message-child .thread-inline-editor .btn-primary",
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) =>
                            [...document.querySelectorAll(
                                ".thread-sidebar .chat-message-child",
                            )].some(
                                (m) =>
                                    m.textContent.includes(title) &&
                                    m.textContent.includes("edited child body") &&
                                    !m.querySelector(".thread-inline-editor"),
                            ),
                        editedGrandchild,
                    ),
                { msg: "child inline edit did not save" },
            );
        });

        await ctx.test("Escape discards a dirty inline draft but keeps the thread open", async () => {
            await page.evaluate((title) => {
                const message = [...document.querySelectorAll(
                    ".thread-sidebar .chat-message-child",
                )].find((m) => m.textContent.includes(title));
                message?.querySelector(".thread-edit-button")?.click();
            }, editedGrandchild);
            await page.waitForSelector(".thread-sidebar .chat-message-child .thread-inline-editor");
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-child .thread-edit-body",
                "discard this draft",
            );
            await page.click(".thread-sidebar .chat-message-child .thread-edit-body");
            await page.keyboard.press("Escape");
            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) => {
                            const sidebar = document.querySelector(".thread-sidebar");
                            const message = [...document.querySelectorAll(
                                ".thread-sidebar .chat-message-child",
                            )].find((m) => m.textContent.includes(title));
                            return (
                                sidebar &&
                                message &&
                                !message.querySelector(".thread-inline-editor") &&
                                !message.textContent.includes("discard this draft")
                            );
                        },
                        editedGrandchild,
                    ),
                { msg: "Escape did not cancel the inline draft cleanly" },
            );
        });

        await ctx.test("Mod+S saves the active inline draft", async () => {
            await page.click(".thread-sidebar .chat-message-root .thread-edit-button");
            await page.waitForSelector(".thread-sidebar .chat-message-root .thread-inline-editor");
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-root .thread-edit-body",
                "saved with Mod+S",
            );
            await page.click(".thread-sidebar .chat-message-root .thread-edit-body");
            await page.keyboard.down("Control");
            await page.keyboard.press("s");
            await page.keyboard.up("Control");
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const root = document.querySelector(
                            ".thread-sidebar .chat-message-root",
                        );
                        return (
                            root?.textContent.includes("saved with Mod+S") &&
                            !root?.querySelector(".thread-inline-editor")
                        );
                    }),
                { msg: "Mod+S did not save the inline draft" },
            );
        });

        await ctx.test("inline editor focuses the title and restores Edit focus", async () => {
            await openRootInlineEditor(page);
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        document.activeElement?.classList.contains("thread-edit-title"),
                    ),
                { msg: "inline editor did not focus its title" },
            );
            await page.keyboard.press("Escape");
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const active = document.activeElement;
                        return (
                            active?.classList.contains("thread-edit-button") &&
                            active?.closest(".chat-message-root")
                        );
                    }),
                { msg: "inline editor did not restore Edit button focus" },
            );

            await page.evaluate((title) => {
                const message = [...document.querySelectorAll(
                    ".thread-sidebar .chat-message-child",
                )].find((m) => m.textContent.includes(title));
                message?.querySelector(".thread-edit-button")?.click();
            }, editedGrandchild);
            await page.waitForSelector(
                ".thread-sidebar .chat-message-child .thread-inline-editor",
            );
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        document.activeElement?.classList.contains("thread-edit-title"),
                    ),
                { msg: "child inline editor did not focus its title" },
            );
            await page.keyboard.press("Escape");
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const active = document.activeElement;
                        return (
                            active?.classList.contains("thread-edit-button") &&
                            active?.closest(".chat-message-child")
                        );
                    }),
                { msg: "child inline editor did not restore Edit focus" },
            );
        });

        await ctx.test("Mod+S follows main editor focus", async () => {
            const mainTitle = `${parent}-main-draft`;
            await startEdit(page);
            await setEditorValue(page, "input.title-input", mainTitle);
            await openRootInlineEditor(page);
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-root .thread-edit-body",
                "thread focus draft",
            );
            await page.click("input.title-input");
            await pressModS(page);

            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) =>
                            document.querySelector("h2.title-display")?.textContent.trim() ===
                                title &&
                            !!document.querySelector(
                                ".thread-sidebar .thread-inline-editor",
                            ),
                        mainTitle,
                    ),
                { msg: "Mod+S did not save the focused main editor" },
            );
            const threadDraft = await page.evaluate(
                () =>
                    document.querySelector(
                        ".thread-sidebar .thread-edit-body",
                    )?.value,
            );
            assert(
                threadDraft === "thread focus draft",
                "Mod+S discarded the unfocused thread draft",
            );
            await page.click(".thread-sidebar .thread-edit-body");
            await page.keyboard.press("Escape");
            await page.waitForFunction(
                () => !document.querySelector(".thread-sidebar .thread-inline-editor"),
            );
        });

        await ctx.test("Escape leaves the focused main editor alone", async () => {
            const mainTitle = `${parent}-escape-draft`;
            await startEdit(page);
            await setEditorValue(page, "input.title-input", mainTitle);
            await openRootInlineEditor(page);
            await page.click("input.title-input");
            await page.keyboard.press("Escape");

            const state = await page.evaluate(() => ({
                threadEditorOpen: !!document.querySelector(
                    ".thread-sidebar .thread-inline-editor",
                ),
                mainTitle: document.querySelector("input.title-input")?.value,
            }));
            assert(state.threadEditorOpen, "Escape closed the unfocused thread draft");
            assert(
                state.mainTitle === mainTitle,
                "Escape changed the focused main editor",
            );

            await page.click(".thread-sidebar .thread-edit-title");
            await page.keyboard.press("Escape");
            await page.waitForFunction(
                () => !document.querySelector(".thread-sidebar .thread-inline-editor"),
            );
            await saveNote(page);
        });

        await ctx.test("Mod+S re-evaluates a clean thread target after focus moves", async () => {
            const mainTitle = `${parent}-clean-thread-main`;
            await startEdit(page);
            await setEditorValue(page, "input.title-input", mainTitle);
            await openRootInlineEditor(page);
            // The draft is clean, so the catalog can snapshot save as disabled
            // while focus is in the thread. Moving focus must not leave Mod+S dead.
            await page.click("input.title-input");
            await pressModS(page);

            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) =>
                            document.querySelector("h2.title-display")?.textContent.trim() ===
                                title &&
                            !!document.querySelector(
                                ".thread-sidebar .thread-inline-editor",
                            ),
                        mainTitle,
                    ),
                { msg: "Mod+S stayed disabled after focus moved to the main editor" },
            );
            await page.click(".thread-sidebar .thread-edit-title");
            await page.keyboard.press("Escape");
            await page.waitForFunction(
                () => !document.querySelector(".thread-sidebar .thread-inline-editor"),
            );
        });

        await ctx.test("dirty inline editor stays visible after a phone resize", async () => {
            const desktop = page.viewport();
            try {
                await openRootInlineEditor(page);
                await setEditorValue(
                    page,
                    ".thread-sidebar .chat-message-root .thread-edit-body",
                    "mobile draft",
                );
                await page.setViewport({ width: 375, height: 812 });
                await assertEventually(
                    async () =>
                        page.evaluate(() => {
                            const sidebar = document.querySelector(".thread-sidebar");
                            const editor = document.querySelector(
                                ".thread-inline-editor",
                            );
                            const cancel = document.querySelector(
                                ".thread-inline-editor .btn-ghost",
                            );
                            if (!sidebar || !editor || !cancel) return false;
                            const rect = editor.getBoundingClientRect();
                            return (
                                getComputedStyle(sidebar).display !== "none" &&
                                rect.left >= 0 &&
                                rect.right <= window.innerWidth &&
                                cancel.getBoundingClientRect().height >= 40 &&
                                document.querySelector(".thread-edit-body")?.value ===
                                    "mobile draft"
                            );
                        }),
                    { msg: "dirty inline editor did not fit the phone viewport" },
                );

                // Blur the input so the main editor's typing guard does not
                // suppress help; this isolates modal stacking from focus policy.
                await page.evaluate(() => document.activeElement?.blur());
                await page.keyboard.down("Shift");
                await page.keyboard.press("?");
                await page.keyboard.up("Shift");
                await page.waitForSelector(".keyboard-shortcuts-modal");
                const stacking = await page.evaluate(() => {
                    const sidebar = document.querySelector(".thread-sidebar");
                    const modal = document.querySelector(".keyboard-shortcuts-modal");
                    const overlay = modal?.parentElement;
                    const top = document.elementFromPoint(
                        window.innerWidth / 2,
                        window.innerHeight / 2,
                    );
                    return {
                        sidebarZ: Number(getComputedStyle(sidebar).zIndex),
                        modalZ: Number(getComputedStyle(overlay).zIndex),
                        modalOnTop: Boolean(top?.closest(".keyboard-shortcuts-modal")),
                    };
                });
                assert(
                    stacking.modalZ > stacking.sidebarZ && stacking.modalOnTop,
                    `mobile editor covered the shortcuts modal: ${JSON.stringify(stacking)}`,
                );
                await page.keyboard.press("Escape");
                await page.waitForFunction(
                    () => !document.querySelector(".keyboard-shortcuts-modal"),
                );

                await page.click(".thread-inline-editor .btn-ghost");
                await page.waitForFunction(
                    () => !document.querySelector(".thread-inline-editor"),
                );
                const display = await page.evaluate(
                    () =>
                        getComputedStyle(
                            document.querySelector(".thread-sidebar"),
                        ).display,
                );
                assert(display === "none", "closed mobile thread editor stayed visible");
            } finally {
                await page.setViewport(desktop);
            }
        });

        await ctx.test("two devices share inline presence and live body frames", async () => {
            const other = await ctx.openDevice();
            try {
                await other.page.goto(page.url(), { waitUntil: "networkidle2" });
                await other.page.waitForSelector(".thread-sidebar");
                await openRootInlineEditor(other.page);
                await openRootInlineEditor(page);
                await assertEventually(
                    async () =>
                        (await page.evaluate(
                            () => !!document.querySelector(".thread-edit-conflict"),
                        )) &&
                        (await other.page.evaluate(
                            () => !!document.querySelector(".thread-edit-conflict"),
                        )),
                    { msg: "inline editing presence did not reach both devices" },
                );

                await setEditorValue(
                    page,
                    ".thread-sidebar .chat-message-root .thread-edit-body",
                    "remote thread body",
                );
                await assertEventually(
                    async () =>
                        other.page.evaluate(
                            () =>
                                document.querySelector(
                                    ".thread-sidebar .thread-edit-body",
                                )?.value === "remote thread body",
                        ),
                    { msg: "remote inline body frame did not arrive" },
                );
            } finally {
                await other.context.close();
                if (await page.$(".thread-sidebar .thread-inline-editor")) {
                    await page.click(".thread-sidebar .thread-edit-body");
                    await page.keyboard.press("Escape");
                    await page.waitForFunction(
                        () =>
                            !document.querySelector(
                                ".thread-sidebar .thread-inline-editor",
                            ),
                    );
                }
            }
        });

        await ctx.test("inline save preserves concurrent metadata changes", async () => {
            const noteID = await page.evaluate(() =>
                Number(
                    document
                        .querySelector(".thread-sidebar .chat-message-root")
                        ?.getAttribute("data-thread-note-id"),
                ),
            );
            assert(noteID > 0, "thread root note id is missing");
            await openRootInlineEditor(page);
            const body = "content saved without stale metadata";
            await setEditorValue(
                page,
                ".thread-sidebar .chat-message-root .thread-edit-body",
                body,
            );

            const concurrent = await page.evaluate(async (id) => {
                const response = await fetch(`/notes/${id}`, {
                    method: "PUT",
                    credentials: "include",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({
                        title: "Concurrent metadata title",
                        body: "concurrent body",
                        parent_id: null,
                        type: "table",
                        custom_data: {
                            columns: [{ key: "c1", name: "Concurrent" }],
                            rows: [
                                {
                                    key: "r1",
                                    cells: { c1: "keep-config" },
                                },
                            ],
                        },
                        tags: ["concurrent-tag"],
                    }),
                });
                return {
                    status: response.status,
                    body: await response.text(),
                };
            }, noteID);
            assert(
                concurrent.status === 200,
                `concurrent metadata PUT failed: ${concurrent.status} ${concurrent.body}`,
            );

            await page.click(
                ".thread-sidebar .chat-message-root .thread-inline-editor .btn-primary",
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        (expected) => {
                            const root = document.querySelector(
                                ".thread-sidebar .chat-message-root",
                            );
                            return (
                                root &&
                                !root.querySelector(".thread-inline-editor") &&
                                root.textContent.includes(expected)
                            );
                        },
                        body,
                    ),
                { msg: "inline content save did not finish" },
            );

            const final = await page.evaluate(async (id) => {
                const response = await fetch(`/notes/${id}`, {
                    credentials: "include",
                });
                return {
                    status: response.status,
                    note: await response.json(),
                };
            }, noteID);
            assert(final.status === 200, "could not reload the inline-edited note");
            assert(
                final.note.title === editedChild && final.note.body === body,
                "inline title/body draft did not win the content update",
            );
            assert(
                final.note.parent_id === null,
                `stale inline save restored the old parent: ${final.note.parent_id}`,
            );
            assert(
                final.note.type === "table",
                `stale inline save reverted the concurrent type: ${final.note.type}`,
            );
            assert(
                JSON.stringify(final.note.tags) ===
                    JSON.stringify(["concurrent-tag"]),
                `stale inline save reverted concurrent tags: ${JSON.stringify(final.note.tags)}`,
            );
            assert(
                final.note.plugin?.config?.rows?.[0]?.cells?.c1 ===
                    "keep-config",
                "stale inline save reverted concurrent plugin config",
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
                        editedChild,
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
