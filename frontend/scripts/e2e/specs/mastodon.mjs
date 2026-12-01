// Mastodon note type: the app logo opens (and creates) the singleton
// mastodon note; instance + write-only token configuration; posting; the
// notifications timeline; the type hidden from the picker once taken.

import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "mastodon",
    async run(ctx) {
        const { page, u } = ctx;

        await ctx.test("the app logo creates + opens the mastodon note", async () => {
            await page.evaluate(() => document.querySelector("img.app-logo")?.click());
            await page.waitForSelector("h2.title-display", { timeout: 15000 });
            const title = await page.evaluate(
                () => document.querySelector("h2.title-display")?.textContent.trim(),
            );
            assert(title === "Mastodon", `logo opened "${title}", want the Mastodon note`);
            // Unconfigured note → settings panel visible right away.
            assert(
                await page.evaluate(() => !!document.querySelector(".masto-settings")),
                "settings panel visible on the unconfigured note",
            );
        });

        await ctx.test("configure instance + token, save, test connection", async () => {
            // The settings panel is open (unconfigured note, view mode).
            await page.type(".masto-settings input[type=text]", ctx.mockMastodon.baseUrl);
            await page.type(".masto-settings input[type=password]", "e2e-mastodon-token");
            // Save the note config (view-mode save button, enabled by dirty).
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find((x) => x.textContent.includes("Save") && x.offsetParent !== null);
                b?.click();
            });
            // Saving re-fetches the note: the configured client replaces the
            // settings panel (composer visible).
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".masto-textarea")),
                { msg: "composer visible after configuring the note" },
            );

            // Enter edit mode: settings reachable again, Test Connection works.
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyE");
            await page.keyboard.up("Control");
            await page.waitForSelector(".masto-settings", { timeout: 10000 });
            // The click can be eaten by a mid-flight note refresh remounting
            // the renderer (job events) — retry the click until the request
            // actually reaches the server.
            let actionInfo = null;
            for (let attempt = 0; attempt < 6 && !actionInfo; attempt++) {
                const respP = page
                    .waitForResponse((r) => r.url().includes("/actions/test_connection"), { timeout: 4000 })
                    .then(async (r) => `${r.status()} ${(await r.text()).slice(0, 120)}`)
                    .catch(() => null);
                await page.evaluate(() => {
                    const b = [...document.querySelectorAll("button")].find((x) => x.textContent.trim() === "Test Connection");
                    b?.click();
                });
                actionInfo = (await respP) || null;
            }
            assert(actionInfo, "test_connection request never reached the server");
            assert(
                actionInfo.startsWith("200"),
                `test_connection responded (${actionInfo})`,
            );
            assert(
                actionInfo.includes('"acct":"tester@masto.example"'),
                `test_connection returned the account (${actionInfo})`,
            );
            // The stored token is write-only: the settings panel never echoes it.
            const tokenValue = await page.evaluate(
                () => document.querySelector(".masto-settings input[type=password]")?.value || "",
            );
            assert(tokenValue === "", `token field must stay write-only (got "${tokenValue}")`);
        });

        await ctx.test("the logo opens the SAME note on later clicks (singleton)", async () => {
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyE");
            await page.keyboard.up("Control"); // leave edit mode first
            await page.evaluate(() => document.querySelector("img.app-logo")?.click());
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const t = document.querySelector("h2.title-display")?.textContent.trim();
                        return t === "Mastodon" && !!document.querySelector(".masto-textarea");
                    }),
                { msg: "logo re-opens the configured mastodon note (client view)" },
            );
        });

        await ctx.test("the mastodon type disappears from the type picker once taken", async () => {
            // The mastodon note's own edit-mode select keeps its own type
            // (singleton types stay listed for the note that holds them) —
            // the check must run on a DIFFERENT note's type select.
            // Ctrl+N can be eaten by the same mid-flight refresh churn the
            // earlier cases see — retry the draft creation until it opens.
            let draftOpen = false;
            for (let attempt = 0; attempt < 6 && !draftOpen; attempt++) {
                await page.keyboard.down("Control");
                await page.keyboard.press("KeyN");
                await page.keyboard.up("Control");
                try {
                    await page.waitForSelector("input.title-input", { timeout: 2500 });
                    draftOpen = true;
                } catch {
                    /* retry */
                }
            }
            assert(draftOpen, "Ctrl+N never opened a draft note");
            const offered = await page.evaluate(() => {
                const sel = [...document.querySelectorAll("select")].find((s) =>
                    [...s.options].some((o) => o.value === "standard"),
                );
                if (!sel) return "no-select";
                return [...sel.options].some((o) => o.value === "mastodon");
            });
            assert(offered === false, `mastodon still offered in the picker (${offered})`);
            await page.keyboard.press("Escape"); // drop the draft, back to notes
        });

        await ctx.test("post a status through the composer", async () => {
            // The picker case left the mastodon note; the logo re-opens it.
            await page.evaluate(() => document.querySelector("img.app-logo")?.click());
            await page.waitForSelector(".masto-textarea", { timeout: 15000 });
            const text = u("toot");
            await page.type(".masto-textarea", text);
            await page.select(".masto-composer-row select", "unlisted");
            // Background job events (auto-title/embedding completions) can
            // refresh the note and remount the renderer mid-interaction,
            // clearing the composer draft — so set + click + confirm in one
            // evaluate and retry the whole cycle if the request never fires.
            let postInfo = null;
            for (let attempt = 0; attempt < 6 && !postInfo; attempt++) {
                const respP = page
                    .waitForResponse((r) => r.url().includes("/actions/post_status"), { timeout: 4000 })
                    .then(async (r) => `${r.status()} ${(await r.text()).slice(0, 120)}`)
                    .catch(() => null);
                await page.evaluate((t) => {
                    const ta = document.querySelector(".masto-textarea");
                    if (ta) {
                        ta.value = t;
                        ta.dispatchEvent(new Event("input"));
                    }
                    const b = [...document.querySelectorAll("button")].find((x) => x.textContent.trim() === "Post");
                    b?.click();
                }, text);
                postInfo = (await respP) || null;
            }
            assert(postInfo, "post_status request never reached the server");
            assert(postInfo.startsWith("200"), `post_status responded (${postInfo})`);
            const posts = ctx.mockMastodon.getPosts();
            assert(
                posts.some((p) => p.status === text && p.visibility === "unlisted"),
                `mock instance received the unlisted post (${JSON.stringify(posts)})`,
            );
            assert(
                ctx.mockMastodon.getAuths().every((a) => a === "Bearer e2e-mastodon-token"),
                `every mock API call carried the configured bearer token (auths: ${JSON.stringify(ctx.mockMastodon.getAuths())})`,
            );
            const cleared = await page.evaluate(() => {
                const ta = document.querySelector(".masto-textarea");
                return ta ? ta.value : "__cleared__";
            });
            assert(cleared === "", "composer cleared after posting");
        });

        await ctx.test("refresh notifications renders the flattened timeline", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find((x) => x.textContent.includes("↻ Refresh"));
                b?.click();
            });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".masto-notif").length === 2),
                { msg: "two notifications rendered" },
            );
            const first = await page.evaluate(() => document.querySelector(".masto-notif")?.textContent || "");
            assert(
                first.includes("Bob Frommock") && first.includes("Hello brave tester & welcome!"),
                `mention rendered as plain text (${first})`,
            );
            assert(!first.includes("<b>"), "notification content is never raw HTML");
            const second = await page.evaluate(
                () => document.querySelectorAll(".masto-notif")[1]?.textContent || "",
            );
            assert(second.includes("follow"), "follow notification present");
        });
    },
};
