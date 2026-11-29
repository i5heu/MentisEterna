// URL routing: /note/<id> deep links, /note/new, popstate (back/forward),
// thread deep links (→ button URL, reload restore, manual thread slug).

import { createNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "url-routing",
    async run(ctx) {
        const { page, baseUrl, u } = ctx;
        const a = u("route-a");
        const b = u("route-b");

        const idA = await createNote(page, { title: a, body: "route body a" });
        await createNote(page, { title: b, body: "route body b" });

        await ctx.test("URL after save is /note/<id>…", async () => {
            const url = page.url();
            assert(
                new RegExp(`/note/${idA}`).test(url) || /\/note\/\d+/.test(url),
                `unexpected URL after save: ${url}`,
            );
        });

        await ctx.test("deep link /note/<id> opens the note directly", async () => {
            await page.goto(`${baseUrl}/note/${idA}`, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        a,
                    ),
                { msg: "deep link did not select the note" },
            );
        });

        await ctx.test("unknown /note/<id> falls back to the root view", async () => {
            await page.goto(`${baseUrl}/note/999999999`, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".no-selection")),
                { msg: "unknown note id did not clear the selection" },
            );
        });

        await ctx.test("/note/new starts a draft editor", async () => {
            await page.goto(`${baseUrl}/note/new`, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector("input.title-input")),
                { msg: "/note/new did not open a draft" },
            );
            // leave it (confirm auto-accepted)
            await page.goto(baseUrl, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
        });

        await ctx.test("back/forward re-select notes via popstate", async () => {
            await selectA();
            await selectB();
            await page.goBack();
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        a,
                    ),
                { msg: "back did not re-select note A" },
            );
            await page.goForward();
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        b,
                    ),
                { msg: "forward did not re-select note B" },
            );
        });

        async function selectA() {
            await page.evaluate((t) => {
                const item = [...document.querySelectorAll(".note-item")].find(
                    (x) => x.querySelector(".note-title")?.textContent.trim() === t,
                );
                item.click();
            }, a);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        a,
                    ),
                { msg: "note A not selected" },
            );
        }
        async function selectB() {
            await page.evaluate((t) => {
                const item = [...document.querySelectorAll(".note-item")].find(
                    (x) => x.querySelector(".note-title")?.textContent.trim() === t,
                );
                item.click();
            }, b);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        b,
                    ),
                { msg: "note B not selected" },
            );
        }

        // ---- thread deep links ----------------------------------------------

        // Staged state for the thread-URL cases: a parent note (root, so it
        // shows in the sidebar) plus a child created through the feed
        // composer (children only live in the parent's feed).
        const threadParent = u("route-thread-parent");
        const threadChild = u("route-thread-child");
        const thread = { parentId: null, childId: null };

        await ctx.test("→ button on a child feed row puts /thread/ in the URL", async () => {
            thread.parentId = await createNote(page, {
                title: threadParent,
                body: "thread parent body for the deep link cases",
            });
            await page.type("input.composer-title", threadChild);
            await page.type("textarea.composer-textarea", "the child whose thread we deep link");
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
                        threadChild,
                    ),
                { msg: "composer child did not appear in the parent feed" },
            );
            await page.evaluate((t) => {
                const msg = [...document.querySelectorAll(".chat-message-child")].find((m) =>
                    m.textContent.includes(t),
                );
                msg.querySelector("button.btn-thread")?.click();
            }, threadChild);
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".thread-sidebar")),
                { msg: "thread sidebar did not open" },
            );
            const url = page.url();
            assert(url.includes("/thread/"), `URL missing /thread/: ${url}`);
            // useNoteUrlSync only parses the leading numeric IDs — pull the
            // child id out of the pushed slug for the manual-deep-link case.
            const m = url.match(/\/thread\/(\d+)/);
            assert(m, `thread slug did not carry the child id: ${url}`);
            thread.childId = Number(m[1]);
        });

        await ctx.test("reload reopens the thread sidebar from the URL", async () => {
            await page.reload({ waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".thread-sidebar")),
                { msg: "thread sidebar did not reopen from the URL" },
            );
            const root = await page.evaluate(
                () => document.querySelector(".thread-sidebar .chat-message-root")?.textContent || "",
            );
            assert(
                root.includes(threadChild),
                "reopened thread sidebar root is not the child note",
            );
        });

        await ctx.test("manual /note/<slug>/thread/<child-slug> deep link opens note + thread", async () => {
            // Mirror useNoteUrlSync's slug format: notePath is
            // "<id>:<ancestor titles…>" and threadNotePath is
            // "<id>:<ancestor titles…>" for the thread chain (parent, then
            // the thread note itself). Only the leading numeric IDs matter
            // to the router — the titles are cosmetic.
            const manual = `${baseUrl}/note/${thread.parentId}:${threadParent}/thread/${thread.childId}:${threadParent}:${threadChild}`;
            // Leave the app first so the deep link is a real navigation,
            // not a no-op on the URL the → button already pushed.
            await page.goto(baseUrl, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await page.goto(manual, { waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        threadParent,
                    ),
                { msg: "manual thread deep link did not select the parent note" },
            );
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".thread-sidebar")),
                { msg: "manual thread deep link did not open the sidebar" },
            );
            const root = await page.evaluate(
                () => document.querySelector(".thread-sidebar .chat-message-root")?.textContent || "",
            );
            assert(root.includes(threadChild), "manual deep link thread root is not the child note");
        });
    },
};
