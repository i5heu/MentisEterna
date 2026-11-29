// URL routing: /note/<id> deep links, /note/new, popstate (back/forward).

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
    },
};
