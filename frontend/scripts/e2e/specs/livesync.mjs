// Live sync over the websocket, cross-device: two browser profiles (fresh
// contexts = two ECDH device ids), same user. Covers the ws indicator,
// remote-save refresh, edit-presence banner, and live body typing.
//
// Why two contexts: pages in the SAME context share one device id, and the
// live-sync handlers ignore frames tagged with their own device id —
// same-context pages can never exercise cross-device sync.

import { createNote, selectNoteByTitle, startEdit, saveNote, setMonacoBody, monacoText } from "../lib/app.mjs";
import { assertEventually } from "../lib/report.mjs";

export default {
    name: "livesync",
    async run(ctx) {
        const { page, u } = ctx;
        const title = u("live-note");

        const device2 = await ctx.openDevice();
        const p2 = device2.page;

        await ctx.test("ws indicator shows connected with latency", async () => {
            // (also creates the shared note — inside a test so a
            // protocol-level hang becomes a failure, not a spec crash)
            await createNote(page, { title, body: "live body version one" });
            for (const p of [page, p2]) {
                await assertEventually(
                    async () =>
                        p.evaluate(
                            () =>
                                !!document.querySelector(".ws-indicator.connected") &&
                                !!document.querySelector(".ws-latency"),
                        ),
                    { msg: "ws indicator not connected", timeout: 20000 },
                );
            }
        });

        await ctx.test("remote save refreshes the note on the other device", async () => {
            await selectNoteByTitle(p2, title);
            // page (author) edits and saves
            await selectNoteByTitle(page, title);
            await startEdit(page);
            await setMonacoBody(page, "live body version two");
            await saveNote(page);
            // p2 (viewer) must pick up the new body without reload
            await assertEventually(
                async () =>
                    p2.evaluate(
                        () =>
                            (document.querySelector(".body-rendered")?.textContent || "").includes(
                                "live body version two",
                            ),
                    ),
                { msg: "remote save did not refresh the other device", timeout: 30000, interval: 500 },
            );
        });

        await ctx.test("editing presence shows the edit-sync banner", async () => {
            // both devices enter edit mode on the same note
            await startEdit(p2);
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".edit-sync-banner")].some((x) =>
                                x.textContent.includes("Editing on another device"),
                            ),
                    ),
                { msg: "edit-sync banner missing on the first device", timeout: 20000, interval: 500 },
            );
        });

        await ctx.test("live body typing streams to the other editing device", async () => {
            // both devices must be in edit mode: page left edit mode when it
            // saved in the remote-save test above
            await startEdit(page);
            await page.click(".body-monaco .monaco-editor");
            await new Promise((r) => setTimeout(r, 400));
            await page.keyboard.type(" live tail typing marker", { delay: 20 });
            await assertEventually(
                async () => (await monacoText(p2)).includes("live tail typing marker"),
                { msg: "live typing did not reach the other device", timeout: 30000, interval: 500 },
            );
        });

        // leave both pages clean (no dirty drafts when the runner closes them)
        await saveNote(page).catch(() => {});
    },
};
