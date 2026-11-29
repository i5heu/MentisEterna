// Attachments: modal open/close, hidden file input upload path, and the
// graceful "media not configured" error (no S3 endpoint in the test server).

import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createNote } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "attachments",
    async run(ctx) {
        const { page, u } = ctx;

        const tmpFile = path.join(os.tmpdir(), `mentis-e2e-attachment-${Date.now()}.txt`);
        fs.writeFileSync(tmpFile, "attachment payload for e2e\n".repeat(20));

        await ctx.test("Attach is disabled for an unsaved draft", async () => {
            await page.click(".new-btn");
            await page.waitForSelector(".editor-pane", { timeout: 15000 });
            const disabled = await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("Attach"),
                );
                return b ? b.disabled : null;
            });
            assert(disabled === true, "Attach should be disabled on a draft without id");
            // abandon the draft (auto-accepts the unsaved-changes confirm)
            await page.click(".new-btn");
            await page.waitForSelector(".no-selection, .editor-pane", { timeout: 10000 });
        });

        await ctx.test("attach modal opens on a saved note", async () => {
            const title = u("attach-note");
            await createNote(page, { title, body: "note with attachment attempt" });
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("Attach"),
                );
                b.click();
            });
            await page.waitForSelector(".upload-modal", { timeout: 15000 });
            const dz = await page.evaluate(
                () => !!document.querySelector(".drop-zone") && document.querySelector(".drop-zone").offsetParent !== null,
            );
            assert(dz, "drop zone not visible in the upload modal");
        });

        await ctx.test("file upload surfaces the media-not-configured error", async () => {
            const input = await page.$("input.file-input-hidden");
            assert(input, "hidden file input not found");
            await input.uploadFile(tmpFile);
            // The media backend is not configured in the test server: the
            // upload must fail and surface an error entry in the modal.
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(".completed-entry.error").length > 0 ||
                            document.querySelectorAll(".upload-modal .msg-error, .upload-modal [class*=error]").length >
                                0,
                    ),
                { msg: "no error surfaced after upload without media backend", timeout: 30000 },
            );
        });

        await ctx.test("modal closes via Done/Close", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".upload-modal button")].find(
                    (x) => /Done|Close/.test(x.textContent),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => !document.querySelector(".upload-modal") || document.querySelector(".upload-modal").offsetParent === null,
                    ),
                { msg: "upload modal did not close" },
            );
        });

        fs.rmSync(tmpFile, { force: true });
    },
};
