// Related-notes chip panel + archive chat (RAG): both are embedding-backed —
// the mock LLM serves deterministic 2560-dim vectors, so both features run
// their full flow against the real server.

import { createNote, selectNoteByTitle } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "related-chat",
    async run(ctx) {
        const { page, u } = ctx;
        const token = `zxqwibble${u("t")}`;
        const noteA = u("rel-a");
        const noteB = u("rel-b");

        await createNote(page, {
            title: noteA,
            body: `Notes about the ${token} capacitor and its resonance chamber`,
        });
        await createNote(page, {
            title: noteB,
            body: `The ${token} capacitor experiments continued with fresh samples`,
        });

        await ctx.test("related-notes panel surfaces a semantic neighbor", async () => {
            await selectNoteByTitle(page, noteA);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            document.querySelectorAll(".related-notes-panel .related-chip").length > 0 &&
                            [...document.querySelectorAll(".related-notes-panel .related-chip")].some(
                                (x) => x.textContent.includes(t),
                            ),
                        noteB,
                    ),
                { msg: `related panel does not list ${noteB}`, timeout: 40000 },
            );
        });

        await ctx.test("archive chat opens with an empty state", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.title.includes("Archive chat"),
                );
                b.click();
            });
            await page.waitForSelector(".archive-chat-modal", { timeout: 10000 });
            const empty = await page.evaluate(
                () => document.querySelector(".chat-empty")?.textContent || "",
            );
            assert(empty.includes("Ask a question"), `unexpected empty state: ${empty}`);
            const askDisabled = await page.evaluate(() => {
                const b = document.querySelector(".archive-chat-modal button.ask-btn");
                return b && b.disabled;
            });
            assert(askDisabled, "Ask button should be disabled for an empty question");
        });

        await ctx.test("a question streams sources and a cited answer", async () => {
            await page.type(".archive-chat-modal input", `what is the ${token} capacitor?`);
            await page.evaluate(() => {
                document.querySelector(".archive-chat-modal button.ask-btn")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".archive-chat-modal .source-chip").length > 0,
                    ),
                { msg: "no source chips appeared", timeout: 40000 },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const a = document.querySelector(".turn-answer");
                        return a && a.textContent.includes("notes [1]");
                    }),
                { msg: "mock cited answer did not render", timeout: 40000 },
            );
            const routing = await page.evaluate(
                () => document.querySelector(".turn-routing")?.textContent || "",
            );
            assert(routing.length > 0, `routing label missing: "${routing}"`);
        });

        // Streaming + thinking: the completion arrives as SSE — reasoning
        // deltas first (visible in the collapsible thinking block), answer
        // deltas after (progressively), markdown applied to the final text.
        await ctx.test("answers stream with visible thinking, then a rendered answer", async () => {
            await page.type(".archive-chat-modal input", `cite the ${token} capacitor again`);
            await page.evaluate(() => {
                document.querySelector(".archive-chat-modal button.ask-btn")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const t = document.querySelector(".turn-thinking .thinking-text");
                        return t && t.textContent.includes("Mock thinking");
                    }),
                { msg: "the model's reasoning (thinking) never showed", timeout: 40000 },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            !!document.querySelector(".turn-answer .ans-cite") &&
                            !document.querySelector(".turn-answer.streaming"),
                    ),
                { msg: "streamed answer never settled into rendered markdown", timeout: 40000 },
            );
            const collapsed = await page.evaluate(() => {
                const d = document.querySelector(".turn-thinking details");
                return d && !d.open;
            });
            assert(collapsed, "thinking must auto-collapse once the answer arrives");
            const thinking = await page.evaluate(
                () => document.querySelector(".turn-thinking .thinking-text")?.textContent || "",
            );
            assert(
                thinking.includes("check the notes"),
                `thinking text wrong: "${thinking}"`,
            );
        });

        await ctx.test("source chip click navigates to the note and closes the modal", async () => {
            await page.evaluate(() => {
                document.querySelector(".archive-chat-modal .source-chip")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            !document.querySelector(".archive-chat-modal") &&
                            !!document.querySelector("h2.title-display"),
                    ),
                { msg: "modal did not close / note did not open" },
            );
        });
    },
};
