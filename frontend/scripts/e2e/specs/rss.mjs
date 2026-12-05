// RSS reader full flow: settings (add feed), refresh action, feed fetch,
// LLM evaluation (mock classify) → points badges, summarizer digest, article
// modal (stored content), read/unread toggle.
//
// Appended cases cover: body rules → warning chip + rejected bucket (banned
// + below-min_points) with the stage-aware ⚡/✎ progress bar, ranked timeline
// ordering (points ranking, read sinks), the settings' evaluate-missing flow
// (staged through a scoped rss_prompt child note whose body makes the mock
// classifier return an evaluation-free reply), and feed deletion with its
// item cascade.

import {
    countSel,
    createNote,
    saveNote,
    selectNoteByTitle,
    setMonacoBody,
    startEdit,
    typeBody,
    waitForTextIn,
} from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

// Body rules typed into the reader note's body for the rejected-bucket cases:
// - "ban: split brains" bans the Distributed Consensus article outright,
// - "quantum widget: 6" penalizes the Quantum Widget article below the
//   min_points floor (the mock classifier scores every clean article 6.84;
//   the phrase occurs in its title + feed snippet, so ≥12 penalty → 0 points),
// - "threshold: 100" disables threshold rejection so only the banned and
//   below-min_points criteria can reject,
// - "bogus rule: notanumber" is the malformed line surfaced as the warning.
const REJECTED_RULES_BODY = [
    "rss rules body for the rejected bucket cases",
    "ban: split brains",
    "quantum widget: 6",
    "threshold: 100",
    "min_points: 3",
    "bogus rule: notanumber",
].join("\n");

// Body of the ordering reader: the small penalty drops the Quantum Widget
// article to 5.84 points (6.84 − 0.5 × 2 occurrences) while the other two
// clean articles keep 6.84 — enough to distinguish the points-ranked order
// from the backend's newest-first order (the penalized article has the
// newest id, yet must rank LAST).
const ORDER_RULES_BODY = ["rss ordering reader body", "quantum widget: 0.5"].join("\n");

// The scoped rss_prompt child body: the mock LLM sniffs "what has changed in
// reality" and answers with a summary-shaped JSON — the classification parses
// but carries no evaluation fields, so every article lands evaluated-but-empty
// (the exact state the "Evaluate missing" action targets).
const BROKEN_PROMPT_BODY = "What has changed in reality?";

// After the fix the prompt contains "significance" (and no summarizer
// keywords), so the mock answers with a real evaluation again.
const FIXED_PROMPT_BODY = "Evaluate the significance of this article for humanity.";

// Enter edit mode of the open rss reader (✎ Edit → settings panel).
async function openReaderEditor(page) {
    await page.evaluate(() => {
        const b = [...document.querySelectorAll("button")].find(
            (x) => x.textContent.trim() === "✎ Edit",
        );
        if (!b) throw new Error("✎ Edit button not found");
        b.click();
    });
    await page.waitForSelector(".rss-editor", { timeout: 15000 });
}

// Leave edit mode without saving (Save is disabled while the editor is clean).
async function leaveReaderEditor(page) {
    await page.evaluate(() => {
        const b = [...document.querySelectorAll("button")].find(
            (x) => x.textContent.trim() === "🖉 View",
        );
        if (!b) throw new Error("🖉 View button not found");
        b.click();
    });
    await page.waitForSelector(".rss-toolbar", { timeout: 15000 });
}

// Add a feed URL in the reader settings and save the note (leaves view mode).
async function addFeedAndSave(page, feedUrl) {
    await page.evaluate(() => {
        const b = [...document.querySelectorAll(".rss-editor button")].find((x) =>
            x.textContent.includes("+ Add feed"),
        );
        if (!b) throw new Error("+ Add feed button not found");
        b.click();
    });
    await page.waitForSelector("input.rss-input-url", { timeout: 10000 });
    await page.type("input.rss-input-url", feedUrl);
    await saveNote(page);
}

// Click "Refresh feeds" in the open reader's view mode.
async function clickRefreshFeeds(page) {
    await assertEventually(
        async () =>
            page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-toolbar button")].find((x) =>
                    x.textContent.includes("Refresh feeds"),
                );
                if (!b || b.disabled) return false;
                b.click();
                return true;
            }),
        { msg: "Refresh feeds button not clickable" },
    );
}

// The evaluation/summarization drains finish in well under a second against
// the mock LLM, so the ⚡/✎ progress bar appears and vanishes between two
// polls. A MutationObserver snapshots the progress text on every DOM mutation
// instead — the recorder survives the whole case and is read out at the end.
async function installProgressRecorder(page) {
    await page.evaluate(() => {
        window.__rssE2E = { progress: [], info: [] };
        const record = () => {
            const p = document.querySelector(".rss-progresstext");
            if (p && p.textContent && !window.__rssE2E.progress.includes(p.textContent)) {
                window.__rssE2E.progress.push(p.textContent);
            }
            document.querySelectorAll(".rss-info").forEach((el) => {
                const t = el.textContent.trim();
                if (t && !window.__rssE2E.info.includes(t)) window.__rssE2E.info.push(t);
            });
        };
        window.__rssE2EObserver = new MutationObserver(record);
        window.__rssE2EObserver.observe(document.body, {
            childList: true,
            subtree: true,
            characterData: true,
        });
    });
}

function recordedProgress(page) {
    return page.evaluate(() => window.__rssE2E.progress);
}

// Timeline cards in DOM order with their points badge and read state.
function timelineCards(page) {
    return page.evaluate(() =>
        [...document.querySelectorAll(".rss-reader > .rss-items > .rss-item")].map((el) => ({
            title: (el.querySelector(".rss-item-title")?.textContent || "").trim(),
            points: (el.querySelector(".rss-badge-points")?.textContent || "")
                .replace(/\s+/g, " ")
                .trim(),
            read: [...el.querySelectorAll(".rss-item-actions button")].some(
                (b) => b.textContent.trim() === "Mark unread",
            ),
        })),
    );
}

export default {
    name: "rss",
    async run(ctx) {
        const { page, u, mockFeed } = ctx;
        const title = u("rss-reader");

        await ctx.test("rss note settings render in edit mode with an empty feed list", async () => {
            await createNote(page, { title, type: "rss", body: "rss reader for e2e" });
            // after save the note is in view mode; go back to edit for settings
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "✎ Edit",
                );
                b.click();
            });
            await page.waitForSelector(".rss-editor", { timeout: 15000 });
            const feeds = await page.evaluate(
                () => document.querySelectorAll(".rss-feed-row").length,
            );
            assert(feeds === 0, `expected 0 feeds, got ${feeds}`);
        });

        await ctx.test("adding a feed URL persists through save", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-editor button")].find(
                    (x) => x.textContent.includes("+ Add feed"),
                );
                b.click();
            });
            await page.waitForSelector("input.rss-input-url", { timeout: 10000 });
            await page.type("input.rss-input-url", mockFeed.feedUrl);
            await saveNote(page);
            // feed chip should appear in the reader view
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".rss-reader, .rss-editor").length > 0,
                    ),
                { msg: "reader view did not render after save" },
            );
        });

        await ctx.test("Refresh feeds fetches items from the local mock feed", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".rss-toolbar button")].find(
                            (x) => x.textContent.includes("Refresh feeds"),
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "Refresh feeds button not clickable" },
            );
            // items stream in after the background job runs
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".rss-item")].some((x) =>
                                x.textContent.includes(t),
                            ),
                        mockFeed.itemTitles[0],
                    ),
                { msg: "mock feed items did not appear", timeout: 90000, interval: 1000 },
            );
            const n = await page.evaluate(() => document.querySelectorAll(".rss-item").length);
            assert(n >= 3, `expected ≥3 items, got ${n}`);
        });

        await ctx.test("LLM evaluation assigns points badges (mock classifier)", async () => {
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".rss-badge-points").length >= 3),
                { msg: "points badges did not appear on items", timeout: 120000, interval: 1500 },
            );
        });

        await ctx.test("article modal shows stored content and a summary digest", async () => {
            await page.evaluate((t) => {
                const item = [...document.querySelectorAll(".rss-item")].find((x) =>
                    x.textContent.includes(t),
                );
                item.querySelector("button.rss-item-title")?.click();
            }, mockFeed.itemTitles[0]);
            await page.waitForSelector(".rss-modal", { timeout: 15000 });
            const content = await page.evaluate(
                () => document.querySelector(".rss-modal")?.textContent || "",
            );
            assert(
                content.includes("Full content") || content.includes("quick brown fox") || content.length > 100,
                `modal lacks stored article text: ${content.slice(0, 200)}`,
            );
            // summarize if not yet summarized (the refresh job may have done it)
            const hasDigest = await page.evaluate(
                () => document.querySelectorAll(".rss-modal-digest .rss-digest-line, .rss-modal-digest p").length > 0,
            );
            if (!hasDigest) {
                await page.evaluate(() => {
                    const b = [...document.querySelectorAll(".rss-modal-actions button")].find(
                        (x) => x.textContent.trim() === "Summarize",
                    );
                    b?.click();
                });
            }
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".rss-modal-digest .rss-digest-line, .rss-modal-digest p")
                            .length > 0,
                    ),
                { msg: "summary digest did not appear", timeout: 60000, interval: 1000 },
            );
            // The modal headline is the summarizer's factual rewrite; the
            // feed's original clickbait title survives underneath it.
            const modalHead = await page.evaluate(() => ({
                headline: document.querySelector(".rss-modal-title")?.textContent.trim() || "",
                original: document.querySelector(".rss-modal-original-title")?.textContent.trim() || "",
            }));
            assert(
                modalHead.headline.includes("Mock factual headline"),
                `modal headline is not the factual rewrite: ${JSON.stringify(modalHead)}`,
            );
            assert(
                modalHead.original.includes(mockFeed.itemTitles[0]),
                `original title line missing: ${JSON.stringify(modalHead)}`,
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-modal button")].find(
                    (x) => x.textContent.trim() === "Close",
                );
                b?.click();
            });
        });

        await ctx.test("cards show the LLM factual headline, original preserved", async () => {
            // The summarize pass rewrites clickbait titles: the card headline
            // is the generated one, and it embeds the original feed title so
            // provenance is never lost (the tooltip carries the original).
            await assertEventually(
                async () =>
                    (await timelineCards(page)).some(
                        (c) =>
                            c.title.includes("Mock factual headline") &&
                            c.title.includes(mockFeed.itemTitles[0]),
                    ),
                { msg: "no card shows the generated factual headline", timeout: 60000, interval: 1000 },
            );
            const tooltip = await page.evaluate(
                () => document.querySelector(".rss-item-title")?.getAttribute("title") || "",
            );
            assert(
                tooltip.includes("LLM-generated factual headline"),
                `headline tooltip lost the original-title note: ${tooltip}`,
            );
        });

        await ctx.test("Mark read toggles per-card state", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-item .rss-item-actions button")].find(
                    (x) => x.textContent.trim() === "Mark read",
                );
                b?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".rss-item .rss-item-actions button")].some(
                                (x) => x.textContent.trim() === "Mark unread",
                            ),
                    ),
                { msg: "card did not flip to Mark unread" },
            );
        });

        // ---- appended cases: rules → rejected bucket ------------------------

        const rulesTitle = u("rss-rules");

        await ctx.test(u("rules body warning chip surfaces a malformed rule line"), async () => {
            await createNote(page, { title: rulesTitle, type: "rss", body: REJECTED_RULES_BODY });
            // the view parses the note body live: the one unparsable
            // rule-shaped line surfaces as the warning chip
            const chip = await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const el = document.querySelector(".rss-meta .rss-chip-warn");
                        return el
                            ? { text: el.textContent.trim(), title: el.getAttribute("title") }
                            : null;
                    }),
                { msg: "rules warning chip did not render" },
            );
            assert(chip.text.includes("unparsable"), `chip text: "${chip.text}"`);
            assert(
                chip.title.includes("invalid points") && chip.title.includes("notanumber"),
                `chip title lacks the parser warning: "${chip.title}"`,
            );
            // the well-formed ban/threshold/min_points/penalty lines parse
            // silently: the rules chip is the only warning
            const warnCount = await page.evaluate(
                () => document.querySelectorAll(".rss-meta .rss-chip-warn").length,
            );
            assert(warnCount === 1, `expected exactly one warning chip, got ${warnCount}`);
            // nothing fetched yet: the rejected toggle exists with a zero count
            const toggle = await page.evaluate(() =>
                [...document.querySelectorAll(".rss-toolbar button")]
                    .find((b) => b.textContent.includes("Rejected"))
                    ?.textContent.replace(/\s+/g, " ").trim(),
            );
            assert(toggle === "Rejected (0)", `rejected toggle before refresh: "${toggle}"`);
        });

        await ctx.test(u("body rules send banned and below-min_points articles to the rejected bucket"), async () => {
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            await installProgressRecorder(page);
            await clickRefreshFeeds(page);
            // the banned and penalized articles never enter the timeline —
            // only the clean EU Cloud article survives it
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => {
                            const cards = [
                                ...document.querySelectorAll(".rss-reader > .rss-items > .rss-item"),
                            ];
                            return cards.length === 1 && cards[0].textContent.includes(t);
                        },
                        mockFeed.itemTitles[1],
                    ),
                { msg: "timeline did not settle on the single clean article", timeout: 90000, interval: 1000 },
            );
            await assertEventually(
                async () => {
                    const badge = await page.evaluate(
                        () =>
                            (document.querySelector(".rss-reader > .rss-items .rss-badge-points")
                                ?.textContent || ""
                            ).replace(/\s+/g, " ").trim(),
                    );
                    return badge === "★ 6.8/10";
                },
                { msg: "clean article never got its points badge" },
            );

            // the rejected bucket toggle counts both rejected articles
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        [...document.querySelectorAll(".rss-toolbar button")].some((b) =>
                            b.textContent.includes("Rejected (2)"),
                        ),
                    ),
                { msg: 'rejected toggle never showed "Rejected (2)"' },
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-toolbar button")].find((x) =>
                    x.textContent.includes("Rejected ("),
                );
                b.click();
            });
            await page.waitForSelector("details.rss-rejected", { timeout: 10000 });
            await page.evaluate(() => {
                document.querySelector("details.rss-rejected").open = true;
            });
            const bucket = await assertEventually(
                async () => {
                    const cards = await page.evaluate(() =>
                        [...document.querySelectorAll("details.rss-rejected .rss-items > .rss-item")].map(
                            (el) => ({
                                title: (el.querySelector(".rss-item-title")?.textContent || "").trim(),
                                digest: !!el.querySelector(".rss-item-digest"),
                                badges: [...el.querySelectorAll(".rss-item-badges .rss-badge")].map((b) =>
                                    b.textContent.replace(/\s+/g, " ").trim(),
                                ),
                            }),
                        ),
                    );
                    return cards.length === 2 ? cards : null;
                },
                { msg: "rejected bucket did not list two articles" },
            );
            const penalized = bucket.find((c) => c.title.includes(mockFeed.itemTitles[2]));
            const banned = bucket.find((c) => c.title.includes(mockFeed.itemTitles[0]));
            assert(penalized, `penalized article missing from bucket: ${JSON.stringify(bucket)}`);
            assert(banned, `banned article missing from bucket: ${JSON.stringify(bucket)}`);
            // rule penalties dragged the points to 0 — below the body's
            // min_points floor of 3 — which is why it was rejected
            assert(
                penalized.badges.includes("★ 0.0/10"),
                `penalized article points badge: ${JSON.stringify(penalized.badges)}`,
            );
            assert(
                penalized.badges.some((b) => /^−\d/.test(b)),
                `penalized article carries no penalty badge: ${JSON.stringify(penalized.badges)}`,
            );
            assert(
                !penalized.badges.includes("banned"),
                `penalized article must be rejected by points, not banned: ${JSON.stringify(penalized.badges)}`,
            );
            assert(
                banned.badges.includes("banned"),
                `banned article carries no banned badge: ${JSON.stringify(banned.badges)}`,
            );
            // The summarize relevance gate (default 5.0 points): the
            // penalized article sits at 0 points — it must NOT have been
            // summarized (no digest, no fake headline, no stuck spinner).
            assert(
                !penalized.digest,
                `below-bar article was summarized despite the relevance gate: ${JSON.stringify(penalized)}`,
            );
            assert(
                !penalized.title.includes("Mock factual headline"),
                `below-bar article got a generated headline: ${penalized.title}`,
            );

            // the stage-aware live progress bar ran for both drains (⚡
            // evaluation, ✎ summarization) and completed
            const seen = (await recordedProgress(page)).map((t) => t.replace(/\s+/g, " ").trim());
            assert(
                seen.some((t) => t.startsWith("⚡ Evaluating")),
                `no evaluate-stage progress recorded: ${JSON.stringify(seen)}`,
            );
            assert(
                seen.some((t) => t.startsWith("✎ Summarizing")),
                `no summarize-stage progress recorded: ${JSON.stringify(seen)}`,
            );
            assert(
                seen.some((t) => /3\/3$/.test(t)),
                `progress never completed: ${JSON.stringify(seen)}`,
            );
            assert(
                await page.evaluate(() => !document.querySelector(".rss-progressbar")),
                "progress bar still visible after the drains finished",
            );
        });

        // ---- appended cases: ranked timeline ordering -----------------------

        const orderTitle = u("rss-order");

        await ctx.test(u("ranked timeline orders unread by points and sinks read articles"), async () => {
            await createNote(page, { title: orderTitle, type: "rss", body: ORDER_RULES_BODY });
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            await clickRefreshFeeds(page);
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".rss-reader > .rss-items > .rss-item").length >= 3,
                    ),
                { msg: "articles did not appear", timeout: 90000, interval: 1000 },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(".rss-reader > .rss-items .rss-badge-points").length >= 3,
                    ),
                { msg: "points badges did not appear", timeout: 60000, interval: 1000 },
            );
            // all unread: ranked by points, so the penalized quantum article
            // (★ 5.8, newest id) sits BELOW both clean 6.8 articles — the
            // reverse of the backend's newest-first order
            const before = await timelineCards(page);
            assert(before.length === 3, `expected 3 cards, got ${before.length}`);
            const qIdx = before.findIndex((c) => c.title.includes(mockFeed.itemTitles[2]));
            assert(
                qIdx === 2,
                `penalized article must rank last among unread, got index ${qIdx}: ${JSON.stringify(before)}`,
            );
            assert(
                before[2].points === "★ 5.8/10",
                `penalized article badge: "${before[2].points}"`,
            );
            assert(
                before[0].points === "★ 6.8/10" && before[1].points === "★ 6.8/10",
                `clean articles badges: ${JSON.stringify(before)}`,
            );
            assert(before.every((c) => !c.read), `articles must start unread: ${JSON.stringify(before)}`);

            // mark the top article read → it sinks below every unread one
            const readTitle = before[0].title;
            await page.evaluate(
                (t) => {
                    const card = [
                        ...document.querySelectorAll(".rss-reader > .rss-items > .rss-item"),
                    ].find((c) => c.textContent.includes(t));
                    [...card.querySelectorAll(".rss-item-actions button")]
                        .find((b) => b.textContent.trim() === "Mark read")
                        .click();
                },
                readTitle,
            );
            await assertEventually(
                async () => {
                    const after = await timelineCards(page);
                    return after.length === 3 && after[2].read && after[2].title === readTitle
                        ? after
                        : null;
                },
                { msg: "the read article did not sink below the unread ones" },
            );
            const after = await timelineCards(page);
            assert(
                !after[0].read && !after[1].read,
                `unread articles must precede the read one: ${JSON.stringify(after)}`,
            );
            // points ranking still holds among the unread pair
            assert(
                after[0].points === "★ 6.8/10" && after[1].points === "★ 5.8/10",
                `unread pair must stay points-ranked: ${JSON.stringify(after)}`,
            );
        });

        // ---- appended cases: settings maintenance actions ------------------

        const evalTitle = u("rss-eval");
        const promptTitle = u("rss-prompt");

        await ctx.test(u("scoped prompt note yields unevaluated articles targeted by Evaluate missing"), async () => {
            await createNote(page, { title: evalTitle, type: "rss", body: "rss evaluate-missing staging reader" });
            // + Child on the reader opens the editor with the reader as the
            // parent — switch the type to rss_prompt and type the prompt body
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button.btn-child")].find((x) =>
                    x.textContent.includes("+ Child"),
                );
                if (!b) throw new Error("+ Child button not found");
                b.click();
            });
            await page.waitForSelector("select.type-select", { timeout: 15000 });
            await page.select("select.type-select", "rss_prompt");
            await page.waitForSelector("input.title-input", { timeout: 10000 });
            await page.click("input.title-input");
            await page.type("input.title-input", promptTitle);
            await typeBody(page, BROKEN_PROMPT_BODY);
            await saveNote(page);
            // saving the child leaves it open — go back to the reader
            await selectNoteByTitle(page, evalTitle);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child")].some((m) =>
                                m.textContent.includes(t),
                            ),
                        promptTitle,
                    ),
                { msg: "prompt child note not visible in the reader feed" },
            );

            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            await clickRefreshFeeds(page);
            // all three articles arrive, none with an evaluation (the scoped
            // prompt made the mock classifier reply without evaluation fields)
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const cards = [...document.querySelectorAll(".rss-reader > .rss-items > .rss-item")];
                        return cards.length >= 3 && cards.every((c) => !c.textContent.includes("⏳"));
                    }),
                { msg: "articles did not settle", timeout: 90000, interval: 1000 },
            );
            await waitForTextIn(page, ".rss-reader", "3 article(s) have no evaluation yet", { timeout: 15000 });
            // the summarizer pass is note-independent, so every article ALSO
            // arrives summarized — mock-feed items never arrive unsummarized,
            // and the Summarize missing guard stays disabled
            await openReaderEditor(page);
            const guards = await page.evaluate(() =>
                [...document.querySelectorAll(".rss-eval-actions button")].map((b) => ({
                    text: b.textContent.replace(/\s+/g, " ").trim(),
                    disabled: b.disabled,
                })),
            );
            const evaluateBtn = guards.find((g) => g.text.startsWith("Evaluate missing"));
            const summarizeBtn = guards.find((g) => g.text.startsWith("Summarize missing"));
            assert(
                evaluateBtn && evaluateBtn.text === "Evaluate missing (3)" && !evaluateBtn.disabled,
                `Evaluate missing must target exactly the 3 unevaluated articles: ${JSON.stringify(guards)}`,
            );
            assert(
                summarizeBtn && summarizeBtn.text === "Summarize missing" && summarizeBtn.disabled,
                `Summarize missing must be disabled (everything summarized): ${JSON.stringify(guards)}`,
            );
            await leaveReaderEditor(page);
        });

        await ctx.test(u("Evaluate missing drains the queue behind a confirm with live progress"), async () => {
            // fix the scoped prompt so the mock classifier answers with a
            // real evaluation again, then run the action
            await page.evaluate(
                (t) => {
                    const msg = [...document.querySelectorAll(".chat-message-child")].find((m) =>
                        m.textContent.includes(t),
                    );
                    if (!msg) throw new Error(`prompt child note not found: ${t}`);
                    msg.querySelector("span.message-author.clickable")?.click();
                },
                promptTitle,
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        promptTitle,
                    ),
                { msg: "prompt note did not open from the reader feed" },
            );
            await startEdit(page);
            await setMonacoBody(page, FIXED_PROMPT_BODY);
            await saveNote(page);

            await selectNoteByTitle(page, evalTitle);
            await openReaderEditor(page);
            await installProgressRecorder(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-eval-actions button")].find((x) =>
                    x.textContent.includes("Evaluate missing"),
                );
                if (!b || b.disabled) throw new Error("Evaluate missing button not clickable");
                b.click(); // window.confirm is auto-accepted by the harness
            });
            // the drain streams stage-aware ⚡ progress per article
            await assertEventually(
                async () => {
                    const seen = await recordedProgress(page);
                    return seen.some((t) => t.replace(/\s+/g, " ").trim().startsWith("⚡ Evaluating 3/3"));
                },
                { msg: "evaluation drain never reached 3/3", timeout: 90000, interval: 500 },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".rss-eval-actions button")].find((x) =>
                            x.textContent.includes("Re-evaluate ALL"),
                        );
                        return b && !b.disabled && !document.querySelector(".rss-progressbar");
                    }),
                { msg: "evaluation never completed", timeout: 90000, interval: 500 },
            );
            // the queue drained: the button loses its count and disables
            const guardsAfter = await page.evaluate(() =>
                [...document.querySelectorAll(".rss-eval-actions button")].map((b) => ({
                    text: b.textContent.replace(/\s+/g, " ").trim(),
                    disabled: b.disabled,
                })),
            );
            const evaluateAfter = guardsAfter.find((g) => g.text.startsWith("Evaluate missing"));
            assert(
                evaluateAfter && evaluateAfter.text === "Evaluate missing" && evaluateAfter.disabled,
                `Evaluate missing must be drained and disabled: ${JSON.stringify(guardsAfter)}`,
            );
            await leaveReaderEditor(page);
            // the view's evaluated counters updated: every article now carries
            // points, and the unevaluated hint is gone
            await assertEventually(
                async () => {
                    const badges = await page.evaluate(() =>
                        [...document.querySelectorAll(".rss-reader > .rss-items .rss-badge-points")].map(
                            (b) => b.textContent.replace(/\s+/g, " ").trim(),
                        ),
                    );
                    return badges.length === 3 && badges.every((t) => t === "★ 6.8/10")
                        ? badges
                        : null;
                },
                { msg: "points badges did not appear after the drain" },
            );
            const hints = await page.evaluate(() =>
                [...document.querySelectorAll(".rss-info")].map((e) => e.textContent.trim()),
            );
            assert(
                !hints.some((t) => t.includes("no evaluation yet")),
                `unevaluated hint still shown: ${JSON.stringify(hints)}`,
            );
            const promptChip = await page.evaluate(() =>
                [...document.querySelectorAll(".rss-meta .rss-chip")]
                    .map((c) => c.textContent.replace(/\s+/g, " ").trim())
                    .find((t) => t.includes("prompt")),
            );
            assert(
                promptChip && promptChip.includes(promptTitle),
                `scoped prompt chip missing: "${promptChip}"`,
            );
        });

        // ---- appended cases: feed deletion -----------------------------------

        await ctx.test(u("deleting the feed in settings empties the reader and cascades its items"), async () => {
            await selectNoteByTitle(page, orderTitle);
            await openReaderEditor(page);
            assert(
                (await countSel(page, ".rss-feed-row")) === 1,
                "expected exactly one feed row before deletion",
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-feed-row button")].find((x) =>
                    x.textContent.trim() === "×",
                );
                if (!b) throw new Error("feed remove button not found");
                b.click();
            });
            assert(
                (await countSel(page, ".rss-feed-row")) === 0,
                "feed row not removed from the editor",
            );
            await saveNote(page);
            // the dropped feed row is deleted on save and its items cascade
            // away with it (ct_rss_items.feed_id → ct_rss_feeds.id): the
            // reader is empty again
            await assertEventually(
                async () => page.evaluate(() => !!document.querySelector(".rss-empty")),
                { msg: "empty reader state did not render after feed deletion" },
            );
            const state = await page.evaluate(() => ({
                items: document.querySelectorAll(".rss-reader > .rss-items > .rss-item").length,
                feedChips: document.querySelectorAll(".rss-feeds .rss-chip").length,
                countsChip:
                    [...document.querySelectorAll(".rss-meta .rss-chip")]
                        .map((c) => c.textContent.replace(/\s+/g, " ").trim())
                        .find((t) => t.includes("articles")) || null,
            }));
            assert(state.items === 0, `items did not cascade away: ${state.items} left`);
            assert(state.feedChips === 0, `feed chips remain: ${state.feedChips}`);
            assert(
                state.countsChip && state.countsChip.includes("0 articles"),
                `counts chip after deletion: "${state.countsChip}"`,
            );
            // persisted: re-entering settings shows an empty feed list
            await openReaderEditor(page);
            assert(
                (await countSel(page, ".rss-feed-row")) === 0,
                "feed list not empty after save",
            );
        });

        // ---- appended case: hostile item links (XSS regression) -----------
        // Whoever publishes a feed controls every <link> element, and the
        // reader binds item URLs to <a :href> verbatim — a javascript: link
        // must be dropped server-side and never render as an anchor anywhere
        // (card, modal), while a plain http link keeps its anchor.

        await ctx.test(u("hostile feed javascript links never render as anchors"), async () => {
            const hostileTitle = u("rss-hostile-reader");
            await createNote(page, {
                title: hostileTitle,
                type: "rss",
                body: "hostile link reader",
            });
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.hostileFeedUrl);
            await clickRefreshFeeds(page);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (evil) =>
                            [...document.querySelectorAll(".rss-item")].some((x) =>
                                x.textContent.includes(evil),
                            ),
                        mockFeed.hostileItemTitles[0],
                    ),
                { msg: "hostile feed items did not appear", timeout: 60000, interval: 1000 },
            );

            const state = await page.evaluate(
                ({ evil, good }) => {
                    const card = (t) =>
                        [...document.querySelectorAll(".rss-item")].find((x) =>
                            x.textContent.includes(t),
                        );
                    const evilCard = card(evil);
                    const goodCard = card(good);
                    return {
                        evilHasAnchor: !!evilCard?.querySelector(".rss-ext"),
                        goodAnchorHref: goodCard?.querySelector(".rss-ext")?.getAttribute("href") || "",
                        javascriptAnchors: document.querySelectorAll('a[href^="javascript:"]').length,
                        javascriptAnyHref: [...document.querySelectorAll("[href]")]
                            .map((el) => el.getAttribute("href"))
                            .filter((h) => h && h.toLowerCase().startsWith("javascript:"))
                            .length,
                    };
                },
                { evil: mockFeed.hostileItemTitles[0], good: mockFeed.hostileItemTitles[1] },
            );
            assert(!state.evilHasAnchor, "javascript: item link rendered as a card anchor");
            assert(
                state.goodAnchorHref === "http://127.0.0.1:1/good-article",
                `plain http link lost its anchor or href: "${state.goodAnchorHref}"`,
            );
            assert(
                state.javascriptAnchors === 0 && state.javascriptAnyHref === 0,
                `javascript: href leaked into the DOM (${state.javascriptAnyHref})`,
            );

            // The article modal must not offer an "Original ↗" anchor either.
            await page.evaluate(
                (evil) => {
                    const item = [...document.querySelectorAll(".rss-item")].find((x) =>
                        x.textContent.includes(evil),
                    );
                    item.querySelector("button.rss-item-title")?.click();
                },
                mockFeed.hostileItemTitles[0],
            );
            await page.waitForSelector(".rss-modal", { timeout: 15000 });
            const modalState = await page.evaluate(() => ({
                originalAnchor: [...document.querySelectorAll(".rss-modal a")].some((a) =>
                    a.textContent.includes("Original"),
                ),
                javascriptHref: [...document.querySelectorAll(".rss-modal [href]")]
                    .map((el) => el.getAttribute("href"))
                    .some((h) => h && h.toLowerCase().startsWith("javascript:")),
            }));
            assert(!modalState.originalAnchor, "modal rendered an Original anchor for a dropped link");
            assert(!modalState.javascriptHref, "modal carries a javascript: href");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-modal button")].find(
                    (x) => x.textContent.trim() === "Close",
                );
                b?.click();
            });
        });
    },
};
