// Markdown rendering of note bodies in view mode.

import { createNote } from "../lib/app.mjs";
import { assert } from "../lib/report.mjs";

export default {
    name: "markdown",
    async run(ctx) {
        const { page, u } = ctx;
        const title = u("md-note");
        const body = [
            "# MD Heading " + title,
            "",
            "A **boldword** and a `codeword` in the same line.",
            "",
            "- item alpha one",
            "- item beta two",
            "",
            "[extlink-md](https://example.com/md-e2e)",
        ].join("\n");

        await ctx.test("markdown body renders heading, bold, code, list, link", async () => {
            await createNote(page, { title, body });

            const out = await page.evaluate(() => {
                const root = document.querySelector(".body-rendered");
                if (!root) return null;
                const h1 = root.querySelector("h1");
                return {
                    h1: h1 ? h1.textContent.trim() : null,
                    strong: !!root.querySelector("strong"),
                    strongText: root.querySelector("strong")?.textContent,
                    code: !!root.querySelector("code"),
                    codeText: root.querySelector("code")?.textContent,
                    lis: [...root.querySelectorAll("li")].map((x) => x.textContent.trim()),
                    link: root.querySelector("a[href='https://example.com/md-e2e']")
                        ? root.querySelector("a[href='https://example.com/md-e2e']").textContent
                        : null,
                };
            });
            assert(out, "no rendered body element");
            assert(out.h1 === `MD Heading ${title}`, `h1 renders as ${out.h1}`);
            assert(out.strong && out.strongText === "boldword", "**bold** not rendered");
            assert(out.code && out.codeText === "codeword", "`code` not rendered");
            assert(
                out.lis.includes("item alpha one") && out.lis.includes("item beta two"),
                `list items wrong: ${JSON.stringify(out.lis)}`,
            );
            assert(out.link === "extlink-md", "markdown link not rendered");
        });

        await ctx.test("empty body renders the placeholder", async () => {
            const t2 = u("md-empty");
            await createNote(page, { title: t2, body: "" });
            const text =
                (await page.evaluate(() => document.querySelector(".body-rendered")?.textContent)) ||
                "";
            // view-mode bodies render through renderEditorPreview — its empty
            // placeholder is "Nothing to preview" (renderMarkdown's "Empty"
            // is for child/thread messages).
            assert(
                text.includes("Nothing to preview"),
                `empty body placeholder wrong, got: ${text}`,
            );
        });
    },
};
