// Jev decision-model user stories, end to end against the real server + UI
// (docs/RSSReader.md §15, rollout stage 7): configure the nested jev block in
// the llm_inferencer singleton through the editor, test the connection, bind
// the RSS evaluation usage to Jev through the usage picker, and watch a
// reader judge its articles with the mock Jev provider (mockjev.mjs) —
// judge chips, expected-value points, vocabulary tags, modal decisions —
// plus the override (judge: llm) and the high_private fallback stories.
//
// Runs AFTER notetypes.mjs (spec order): that spec creates the
// llm_inferencer singleton (provider "compatible" → mockllm, tiers mock-*),
// and its last case resets usage mappings + default tier, so this spec starts
// from a clean mapping slate and adds only the jev block + rss_classify binding.

import {
    createNote,
    saveNote,
    startEdit,
    selectNoteByTitle,
    waitForTextIn,
} from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";
import { MOCK_JEV_KEY, MOCK_JEV_MODEL_ECHO } from "../lib/mockjev.mjs";

// --- reader helpers (mirroring specs/rss.mjs; specs are self-contained) ---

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

// Cards in DOM order: title text, points badge, judge chip, tag chips.
function readerCards(page) {
    return page.evaluate(() =>
        [...document.querySelectorAll(".rss-reader > .rss-items > .rss-item")].map((el) => ({
            title: (el.querySelector(".rss-item-title")?.textContent || "").trim(),
            points: (el.querySelector(".rss-badge-points")?.textContent || "")
                .replace(/\s+/g, " ")
                .trim(),
            judge: (el.querySelector(".rss-badge-judge")?.textContent || "")
                .replace(/\s+/g, " ")
                .trim(),
            tags: [...el.querySelectorAll(".rss-badge-tag")].map((t) => t.textContent.trim()),
        })),
    );
}

// --- inferencer helpers -----------------------------------------------------

// Open the llm_inferencer singleton, creating it first when the spec runs
// filtered (specs/notetypes.mjs normally creates it in full runs; its title
// prefix is "inferencer-" either way).
async function ensureInferencer(page, u) {
    const exists = await page.evaluate(() =>
        [...document.querySelectorAll(".note-item")].some((x) =>
            (x.querySelector(".note-title")?.textContent || "").startsWith("inferencer-"),
        ),
    );
    if (!exists) {
        await createNote(page, { title: u("inferencer"), type: "llm_inferencer", body: "" });
    }
}

// Open the llm_inferencer singleton, retrying the click until the server
// view arrived (the note fetch can fail transiently under load).
async function openInferencer(page) {
    const clickItem = () =>
        page.evaluate(() => {
            const item = [...document.querySelectorAll(".note-item")].find((x) =>
                (x.querySelector(".note-title")?.textContent || "").startsWith("inferencer-"),
            );
            if (!item) throw new Error("llm_inferencer note missing from the sidebar");
            item.click();
        });
    await clickItem();
    await page.waitForSelector(".infx", { timeout: 15000 });
    for (let attempt = 0; attempt < 3; attempt++) {
        const loaded = await page.evaluate(() =>
            [...document.querySelectorAll(".infx table.infx-table")].some((t) =>
                (t.querySelector("thead")?.textContent || "").includes("This note"),
            ),
        );
        if (loaded) return;
        await clickItem();
        await new Promise((r) => setTimeout(r, 400));
    }
}

// The inputs of the editor's "Jev (decision model)" section, located by
// walking the siblings after its h4 (base URL, model, API key).
function jevSectionInputs(page) {
    return page.evaluate(() => {
        const h = [...document.querySelectorAll("h4.infx-sub")].find((x) =>
            x.textContent.includes("Jev (decision model)"),
        );
        if (!h) return null;
        const inputs = [];
        let el = h.nextElementSibling;
        while (el && !el.matches("h4.infx-sub")) {
            inputs.push(...el.querySelectorAll("input"));
            el = el.nextElementSibling;
        }
        return inputs.map((i) => ({
            type: i.type,
            placeholder: i.placeholder,
            value: i.value,
        }));
    });
}

// Set an input's value the Vue-compatible way (native setter + input event).
async function setInputValue(page, handle, value) {
    await page.evaluate(
        (el, v) => {
            const setter = Object.getOwnPropertyDescriptor(
                window.HTMLInputElement.prototype,
                "value",
            ).set;
            setter.call(el, v);
            el.dispatchEvent(new Event("input", { bubbles: true }));
        },
        handle,
        value,
    );
}

// ElementHandles of the jev section's three inputs (base URL, model, key),
// located by walking the siblings after the section's h4.
async function jevInputHandles(page) {
    const count = await page.evaluate(() => {
        const head = [...document.querySelectorAll("h4.infx-sub")].find((x) =>
            x.textContent.includes("Jev (decision model)"),
        );
        if (!head) return 0;
        let n = 0;
        let el = head.nextElementSibling;
        while (el && !el.matches("h4.infx-sub")) {
            n += el.querySelectorAll("input").length;
            el = el.nextElementSibling;
        }
        return n;
    });
    const handles = [];
    for (let i = 0; i < count; i++) {
        const handle = await page.evaluateHandle((idx) => {
            const head = [...document.querySelectorAll("h4.infx-sub")].find((x) =>
                x.textContent.includes("Jev (decision model)"),
            );
            const inputs = [];
            let el = head.nextElementSibling;
            while (el && !el.matches("h4.infx-sub")) {
                inputs.push(...el.querySelectorAll("input"));
                el = el.nextElementSibling;
            }
            return inputs[idx];
        }, i);
        handles.push(handle);
    }
    return handles;
}

export default {
    name: "jev",
    async run(ctx) {
        const { page, u, mockFeed, mockJev } = ctx;

        // ---- story 1: configure the jev block through the editor ----------

        await ctx.test(u("jev block configurable in the llm_inferencer editor (write-only key)"), async () => {
            await ensureInferencer(page, u);
            await openInferencer(page);
            await startEdit(page);
            await assertEventually(
                async () => (await jevSectionInputs(page)) !== null,
                { msg: "Jev (decision model) section did not render in the editor" },
            );
            const handles = await jevInputHandles(page);
            assert(handles.length === 3, `expected 3 jev inputs, got ${handles.length}`);
            await setInputValue(page, handles[0], mockJev.baseUrl);
            await setInputValue(page, handles[1], "jev-e2e");
            await setInputValue(page, handles[2], MOCK_JEV_KEY);
            await saveNote(page);

            // write-only: re-opening the editor never echoes the key back,
            // and the placeholder reports the stored state
            await openInferencer(page);
            await startEdit(page);
            await assertEventually(
                async () => {
                    const inputs = await jevSectionInputs(page);
                    return inputs && inputs[2].placeholder.includes("stored") ? inputs : null;
                },
                { msg: "jev key placeholder did not report the stored key" },
            );
            const inputs = await jevSectionInputs(page);
            assert(inputs[2].value === "", `jev key echoed back: "${inputs[2].value}"`);
            assert(
                inputs[0].value === mockJev.baseUrl && inputs[1].value === "jev-e2e",
                `jev block did not round-trip: ${JSON.stringify(inputs)}`,
            );
            // leave the editor without changes
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "🖉 View",
                );
                b?.click();
            });
        });

        // ---- story 2: test connection through the jev arm ------------------

        await ctx.test(u("jev test connection answers with the versioned model + probability"), async () => {
            await openInferencer(page);
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const h = [...document.querySelectorAll("h4.infx-sub")].find((x) =>
                            x.textContent.includes("Jev (decision model)"),
                        );
                        if (!h) return false;
                        let el = h.nextElementSibling;
                        while (el && !el.matches("h4.infx-sub")) {
                            const b = [...el.querySelectorAll("button")].find(
                                (x) => x.textContent.trim() === "Test",
                            );
                            if (b && !b.disabled) {
                                b.click();
                                return true;
                            }
                            el = el.nextElementSibling;
                        }
                        return false;
                    }),
                { msg: "jev Test button not clickable" },
            );
            await assertEventually(
                async () =>
                    page.evaluate((echo) => {
                        const h = [...document.querySelectorAll("h4.infx-sub")].find((x) =>
                            x.textContent.includes("Jev (decision model)"),
                        );
                        if (!h) return false;
                        let el = h.nextElementSibling;
                        while (el && !el.matches("h4.infx-sub")) {
                            const r = el.querySelector(".infx-test-result");
                            if (r && r.textContent.includes("✓")) {
                                return (
                                    r.textContent.includes(echo) && r.textContent.includes("p 0.97")
                                );
                            }
                            el = el.nextElementSibling;
                        }
                        return false;
                    }, MOCK_JEV_MODEL_ECHO),
                { msg: "jev test connection did not succeed", timeout: 30000 },
            );
            // the mock saw the bearer key flow through
            assert(
                mockJev.state.lastAuth === `Bearer ${MOCK_JEV_KEY}`,
                `mock jev auth header: "${mockJev.state.lastAuth}"`,
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "🖉 View",
                );
                b?.click();
            });
        });

        // ---- story 3: bind the RSS evaluation usage to Jev ------------------

        await ctx.test(u("RSS evaluation usage binds to Jev through the usage picker"), async () => {
            await openInferencer(page);
            await startEdit(page);
            // the "Jev" mode option appears only for decision usages once the
            // jev block is configured (server view) — wait for it
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                            (r.querySelector(".infx-usage-label")?.textContent || "").includes(
                                "RSS Evaluation",
                            ),
                        );
                        if (!row) return false;
                        const mode = row.querySelector(".infx-usage-controls select.infx-select");
                        return [...(mode?.options || [])].some((o) => o.value === "jev");
                    }),
                { msg: "Jev mode option never appeared for the RSS Evaluation usage" },
            );
            await page.evaluate(() => {
                const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                    (r.querySelector(".infx-usage-label")?.textContent || "").includes(
                        "RSS Evaluation",
                    ),
                );
                const mode = row.querySelector(".infx-usage-controls select.infx-select");
                mode.value = "jev";
                mode.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await saveNote(page);
            // the row now resolves through the jev block (usage rows render
            // in the editor)
            await openInferencer(page);
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                            (r.querySelector(".infx-usage-label")?.textContent || "").includes(
                                "RSS Evaluation",
                            ),
                        );
                        return row && row.textContent.includes("jev (decision model)");
                    }),
                { msg: "RSS Evaluation row did not resolve through jev after save" },
            );
        });

        // ---- story 4: a reader judged by Jev end to end ---------------------

        const jevTitle = u("jev-reader");

        await ctx.test(u("reader with judge: jev + tag vocabulary is judged by the mock Jev provider"), async () => {
            await createNote(page, {
                title: jevTitle,
                type: "rss",
                body: ["jev reader body", "judge: jev", "tag: quantum"].join("\n"),
            });
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            const callsBefore = mockJev.state.calls;
            await clickRefreshFeeds(page);

            // all three articles judged by Jev: judge chip + expected-value
            // points (8.0 with the mock's deterministic distributions)
            await assertEventually(
                async () => {
                    const cards = await readerCards(page);
                    return cards.length >= 3 &&
                        cards.every((c) => c.judge === "jev · 60%" && c.points === "★ 8.0/10")
                        ? cards
                        : null;
                },
                { msg: "jev judge chips / 8.0 points never appeared", timeout: 120000, interval: 1000 },
            );
            const cards = await readerCards(page);
            // the vocabulary tag lands only on the article whose text contains
            // the phrase (the mock answers the noul question from the state)
            const quantum = cards.find((c) => c.title.includes("Quantum Widget"));
            const others = cards.filter((c) => !c.title.includes("Quantum Widget"));
            assert(quantum, `quantum article missing: ${JSON.stringify(cards)}`);
            assert(
                quantum.tags.includes("quantum"),
                `quantum article lacks the vocabulary tag: ${JSON.stringify(quantum)}`,
            );
            assert(
                others.every((c) => !c.tags.includes("quantum")),
                `tag leaked to other articles: ${JSON.stringify(others)}`,
            );
            // the mock provider really served the drain: one Decide per
            // article, each carrying that article's title in the state
            assert(
                mockJev.state.calls - callsBefore >= 3,
                `mock jev calls = ${mockJev.state.calls - callsBefore}, want ≥3`,
            );
            for (const t of mockFeed.itemTitles) {
                assert(
                    mockJev.state.titles.some((x) => (x || "").includes(t.replace("Mock Feed: ", ""))),
                    `mock jev never saw article "${t}": ${JSON.stringify(mockJev.state.titles)}`,
                );
            }

            // the settings line reports the effective judge + jev status
            await openReaderEditor(page);
            await waitForTextIn(page, ".rss-scoring-line", "Judge: jev", { timeout: 15000 });
            const scoringLine = await page.evaluate(
                () => document.querySelector(".rss-scoring-line")?.textContent.replace(/\s+/g, " ").trim() || "",
            );
            assert(
                scoringLine.includes("requested: jev") &&
                    scoringLine.includes(`Jev: jev-e2e @ ${mockJev.baseUrl}`),
                `scoring line: "${scoringLine}"`,
            );
            await leaveReaderEditor(page);
        });

        await ctx.test(u("article modal shows the Jev decisions and judge chip"), async () => {
            await selectNoteByTitle(page, jevTitle);
            // click the card title until the modal is actually open — the
            // note refetch after selectNoteByTitle re-renders the cards, so
            // a single click can land on a detached button; the click branch
            // returns false so the loop keeps polling until .rss-modal really
            // exists (a dispatched click alone is not success)
            await assertEventually(
                async () => {
                    const open = await page.evaluate(() => !!document.querySelector(".rss-modal"));
                    if (open) return true;
                    await page.evaluate(() => {
                        const card = [...document.querySelectorAll(".rss-item")].find((x) =>
                            x.textContent.includes("Quantum Widget"),
                        );
                        card?.querySelector("button.rss-item-title")?.click();
                    });
                    return false;
                },
                { msg: "article modal did not open", timeout: 30000, interval: 500 },
            );
            // the judge chip and the decisions detail render asynchronously
            // (the get_item detail load), so retry until they appear
            const chip = await assertEventually(
                async () => {
                    const c = await page.evaluate(
                        () =>
                            document
                                .querySelector(".rss-modal .rss-chip-judge")
                                ?.textContent.replace(/\s+/g, " ")
                                .trim() || "",
                    );
                    return c === "jev · 60%" ? c : null;
                },
                { msg: "modal judge chip did not render", timeout: 15000, interval: 500 },
            );
            assert(chip === "jev · 60%", `modal judge chip: "${chip}"`);
            const rows = await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const d = document.querySelector("details.rss-modal-decisions");
                        if (!d) return null;
                        d.open = true;
                        const out = [...d.querySelectorAll(".rss-decision-row")].map((r) => ({
                            id: r.querySelector(".rss-decision-id")?.textContent.trim() || "",
                            text: r.querySelector(".rss-decision-text")?.textContent.replace(/\s+/g, " ").trim() || "",
                        }));
                        return out.length >= 7 ? out : null;
                    }),
                { msg: "modal decisions section did not render", timeout: 15000, interval: 500 },
            );
            const sig = rows.find((r) => r.id === "significance");
            const neg = rows.find((r) => r.id === "negativity");
            const tag = rows.find((r) => r.id === "tag_quantum");
            assert(
                sig && sig.text.includes("expected 6") && sig.text.includes("confidence 80%"),
                `significance row: ${JSON.stringify(sig)}`,
            );
            assert(neg && neg.text.includes("p = 0%"), `negativity row: ${JSON.stringify(neg)}`);
            assert(tag && tag.text.includes("p = 90%"), `tag row: ${JSON.stringify(tag)}`);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".rss-modal button")].find(
                    (x) => x.textContent.trim() === "Close",
                );
                b?.click();
            });
        });

        // ---- story 5: judge: llm overrides the jev binding ------------------

        await ctx.test(u("judge: llm reader keeps the chat-LLM classifier despite the jev binding"), async () => {
            const llmTitle = u("jev-llm-override");
            await createNote(page, {
                title: llmTitle,
                type: "rss",
                body: ["llm override reader", "judge: llm"].join("\n"),
            });
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            const callsBefore = mockJev.state.calls;
            await clickRefreshFeeds(page);
            await assertEventually(
                async () => {
                    const cards = await readerCards(page);
                    return cards.length >= 3 &&
                        cards.every((c) => c.judge === "llm" && c.points === "★ 6.8/10")
                        ? cards
                        : null;
                },
                { msg: "llm-override reader did not classify via the chat LLM", timeout: 120000, interval: 1000 },
            );
            assert(
                mockJev.state.calls === callsBefore,
                `jev was called despite judge: llm (${mockJev.state.calls - callsBefore} calls)`,
            );
        });

        // ---- story 6: high_private reader never reaches Jev ------------------

        await ctx.test(u("high_private reader falls back to the local LLM with a warning"), async () => {
            const privTitle = u("jev-private-reader");
            await createNote(page, {
                title: privTitle,
                type: "rss",
                body: ["private jev reader", "judge: jev"].join("\n"),
            });
            await openReaderEditor(page);
            await addFeedAndSave(page, mockFeed.feedUrl);
            // mark the reader highly private through the editor-toolbar lock
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll("button.pin-editor-btn")].find((x) =>
                            x.textContent.includes("🔒"),
                        );
                        if (!b) return false;
                        b.click();
                        return true;
                    }),
                { msg: "privacy lock button not found" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(".note-item.active .pin-indicator.private-lock")
                                .length > 0,
                    ),
                { msg: "privacy lock did not engage" },
            );
            // still in view mode (addFeedAndSave saved) — refresh directly
            const callsBefore = mockJev.state.calls;
            await clickRefreshFeeds(page);
            // the drain refuses Jev (remote) for private content and falls
            // back to the local chat LLM (mockllm): llm judge chips + the
            // mock classifier's 6.8 points, and NO jev calls
            await assertEventually(
                async () => {
                    const cards = await readerCards(page);
                    return cards.length >= 3 &&
                        cards.every((c) => c.judge === "llm" && c.points === "★ 6.8/10")
                        ? cards
                        : null;
                },
                { msg: "private reader did not fall back to the local LLM", timeout: 120000, interval: 1000 },
            );
            assert(
                mockJev.state.calls === callsBefore,
                `jev was called for a high_private reader (${mockJev.state.calls - callsBefore} calls)`,
            );
            // the settings surface the privacy warning
            await openReaderEditor(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const w = document.querySelector(".rss-scoring-warn");
                        return w && w.textContent.includes("highly private") ? w.textContent : null;
                    }),
                { msg: "privacy fallback warning did not render in settings" },
            );
            await leaveReaderEditor(page);
        });
    },
};
