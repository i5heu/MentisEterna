// Mastodon note type: the app logo opens (and creates) the singleton
// mastodon note; OAuth login (opens the instance authorize page in a NEW
// TAB, the callback finishes server-side and this tab picks the token up
// from the oauth_completed notes.changed broadcast);
// posting; the notifications timeline; the type hidden from the picker once
// taken.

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

        await ctx.test("log in via OAuth in a new tab (only auth option)", async () => {
            // The settings panel is open (unconfigured note, view mode).
            // Login is OAuth-only: the manual token field must be gone.
            assert(
                await page.evaluate(
                    () => !document.querySelector(".masto-settings input[type=password]"),
                ),
                "no manual token field (OAuth-only login)",
            );
            await page.type(".masto-settings input[type=text]", ctx.mockMastodon.baseUrl);

            // The app identity (name + website shown under posts as
            // "via <name>") is customizable: set both before connecting.
            await page.evaluate(() => {
                const byLabel = (label) =>
                    [...document.querySelectorAll(".masto-settings .masto-field")]
                        .find((f) =>
                            f.querySelector(".masto-label")?.textContent.includes(label),
                        )
                        ?.querySelector("input");
                for (const [label, value] of [
                    ["APP NAME", "E2E Custom Client"],
                    ["APP WEBSITE", "https://e2e-client.example"],
                ]) {
                    const input = byLabel(label);
                    if (!input) throw new Error(`missing settings field: ${label}`);
                    input.value = value;
                    input.dispatchEvent(new Event("input", { bubbles: true }));
                }
            });

            // Clicking Connect opens the authorize page in a NEW TAB; the
            // mock instance auto-consents and bounces to the app's callback,
            // which finishes the login and renders the completion page there.
            const browserObj = ctx.page.browser();
            const popupPromise = (async () => {
                const target = await browserObj.waitForTarget(
                    (t) => t.url().includes("/oauth/authorize") || t.url().includes("/oauth/mastodon/callback"),
                    { timeout: 15000 },
                );
                const popup = await target.page();
                await popup.waitForFunction(
                    () =>
                        location.pathname === "/oauth/mastodon/callback" &&
                        /Logged in as|Mastodon login failed/.test(
                            document.body?.textContent || "",
                        ),
                    { timeout: 15000 },
                );
                return popup;
            })();
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find((x) =>
                    x.textContent.trim() === "Connect with Mastodon",
                );
                b?.click();
            });
            const popup = await popupPromise;

            const popupText = await popup.evaluate(() => document.body?.textContent || "");
            assert(
                popupText.includes("Logged in as @tester@masto.example"),
                `completion page names the account (${popupText.trim().slice(0, 120)})`,
            );
            assert(
                popupText.includes("close this tab"),
                "completion page tells the user the tab can be closed",
            );

            // The authorize request carried the app's callback (built from
            // the origin the page was opened on) and a state.
            const authorize = ctx.mockMastodon.getAuthorizeCalls();
            assert(authorize.length >= 1, "instance received an authorize request");
            const lastAuth = authorize[authorize.length - 1];
            assert(
                (lastAuth.redirect_uri || "").endsWith("/oauth/mastodon/callback"),
                `authorize redirect_uri points at the app callback (${lastAuth.redirect_uri})`,
            );
            assert(
                (lastAuth.redirect_uri || "").startsWith(ctx.server.baseUrl),
                `redirect_uri adapted to the URL the page was opened on (${lastAuth.redirect_uri})`,
            );
            assert(lastAuth.response_type === "code", "response_type=code");
            assert(!!lastAuth.state, "authorize request carried a state");

            // The server exchanged the code server-side (exactly once).
            const tokens = ctx.mockMastodon.getTokenRequests();
            assert(tokens.length === 1, `exactly one token exchange (${tokens.length})`);
            assert(
                tokens[0].code === "mock-auth-code" && tokens[0].grant_type === "authorization_code",
                `token exchange carried the code (${JSON.stringify(tokens[0])})`,
            );
            assert(
                tokens[0].redirect_uri === lastAuth.redirect_uri,
                "token exchange redirect_uri matches the authorize request",
            );

            // The instance registered the app with the CUSTOM identity
            // typed into the settings panel before connecting.
            const apps = ctx.mockMastodon.getApps();
            const lastApp = apps[apps.length - 1];
            assert(
                lastApp.client_name === "E2E Custom Client",
                `app registered with the custom name (${lastApp.client_name})`,
            );
            assert(
                lastApp.website === "https://e2e-client.example",
                `app registered with the custom website (${lastApp.website})`,
            );

            // THIS tab picks up the stored token from the oauth_completed
            // broadcast and switches to the client.
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".masto-textarea")),
                { msg: "original tab picked up the OAuth login (composer visible)" },
            );
            await popup.close();
        });

        await ctx.test("test connection in edit mode (token stays server-side)", async () => {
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
            // OAuth-only: there is no token field whose value could leak.
            assert(
                await page.evaluate(
                    () => ![...document.querySelectorAll(".masto-settings input")].some((i) => i.type === "password"),
                ),
                "no password/token input exists in the settings",
            );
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
            // The mastodon note's own edit-mode picker keeps its own type
            // (singleton types stay listed for the note that holds them) —
            // the check must run on a DIFFERENT note's type picker.
            // Ctrl+N can be eaten by mid-flight refresh churn (job events
            // remount the editor and can drop the unsaved draft entirely) —
            // retry the WHOLE cycle (open draft → wait for the type picker)
            // until one draft survives long enough to read its options.
            // The poll sentinel is a STRING: assertEventually only stops on
            // truthy, and "not offered" must not read as "keep polling".
            let offered = null;
            for (let attempt = 0; attempt < 4 && offered === null; attempt++) {
                let draftOpen = false;
                for (let inner = 0; inner < 6 && !draftOpen; inner++) {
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
                if (!draftOpen) continue;
                try {
                    // Monaco mounts lazily into the fresh draft and STEALS
                    // FOCUS on mount — wait for it + settle before touching
                    // the picker, or the steal blurs the input mid-read.
                    await page
                        .waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 })
                        .catch(() => {});
                    await new Promise((r) => setTimeout(r, 400));
                    // Open the searchable picker's dropdown (focus + ArrowDown)
                    // and read its option values.
                    await page.evaluate(() =>
                        document
                            .querySelector(".note-type-picker .note-type-input")
                            ?.focus(),
                    );
                    await page.keyboard.press("ArrowDown");
                    offered = await assertEventually(
                        async () =>
                            page.evaluate(() => {
                                const input = document.querySelector(
                                    ".note-type-picker .note-type-input",
                                );
                                if (!input) return null; // not rendered yet — keep polling
                                const opts = [
                                    ...document.querySelectorAll(
                                        ".note-type-picker .note-type-option",
                                    ),
                                ];
                                if (opts.length === 0) return null; // dropdown not open yet
                                return opts.some((o) => o.dataset.value === "mastodon")
                                    ? "offered"
                                    : "absent";
                            }),
                        { msg: "draft type picker rendered with its options" },
                        { timeout: 8000 },
                    );
                    await page.keyboard.press("Escape"); // close the dropdown
                } catch {
                    offered = null; // draft lost to churn — open a fresh one
                }
            }
            assert(offered !== null, "no draft stayed open long enough to read its type picker");
            assert(offered === "absent", `mastodon still offered in the picker (${offered})`);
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
                ctx.mockMastodon.getAuths().every((a) => a === "Bearer e2e-oauth-token"),
                `every mock API call carried the OAuth-issued bearer token (auths: ${JSON.stringify(ctx.mockMastodon.getAuths())})`,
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
