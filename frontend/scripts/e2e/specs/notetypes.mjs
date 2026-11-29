// Note-type plugin system: type picker, one representative flow per type
// (checklist, task + subtasks, want, index, gridfinity, recipe, overviews,
// home, print), and the llm_inferencer singleton (create → hidden from the
// picker → config → test connection against the mock provider).

import { createNote, saveNote, startEdit } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "notetypes",
    async run(ctx) {
        const { page, u } = ctx;

        await ctx.test("type picker lists the registry types", async () => {
            await page.click(".new-btn");
            await page.waitForSelector("select.type-select", { timeout: 15000 });
            const labels = await page.evaluate(() =>
                [...document.querySelectorAll("select.type-select option")].map(
                    (x) => x.textContent.trim(),
                ),
            );
            for (const want of ["Standard Note", "Recipe", "Task", "RSS Reader", "LLM Inferencer"]) {
                assert(labels.includes(want), `type picker lacks ${want}: ${labels}`);
            }
            // abandon the draft
            await page.click(".new-btn");
        });

        await ctx.test("example checklist: add items, toggle, persist", async () => {
            const t = u("checklist");
            await createNote(page, { title: t, type: "example", body: "checklist note" });
            await startEdit(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".checklist-editor button")].find(
                    (x) => x.textContent.includes("+ Add Item"),
                );
                b.click();
            });
            await page.waitForSelector("input.checklist-input", { timeout: 10000 });
            await page.type("input.checklist-input", "check one");
            await page.keyboard.press("Enter");
            await saveNote(page);
            const items = await page.evaluate(
                () => document.querySelectorAll(".checklist-editor .checklist-row, .checklist-editor .checklist-mark")
                    .length,
            );
            assert(items >= 1, `checklist item not persisted (${items})`);
        });

        await ctx.test("task: quick status + LLM-generated subtasks", async () => {
            const t = u("task");
            await createNote(page, { title: t, type: "task", body: "a task to organize" });
            // view mode quick status
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".quick-status-btn").length >= 3),
                { msg: "quick status buttons missing" },
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".quick-status-btn")].find(
                    (x) => x.textContent.includes("Done"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".status-badge")].some(
                                (x) => x.classList.contains("status-done"),
                            ),
                    ),
                { msg: "status badge did not flip to done" },
            );
            // generate subtasks through the LLM (mock returns 3)
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".task-editor button")].find(
                            (x) => x.textContent.includes("Generate Subtasks"),
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "Generate Subtasks button not clickable" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        if (document.querySelectorAll(".subtask-row").length >= 3) return true;
                        const err = document.querySelector(".subtask-toggle-error");
                        if (err && err.textContent.trim().length > 0) {
                            throw new Error(`subtask generation error: ${err.textContent.trim()}`);
                        }
                        return false;
                    }),
                { msg: "mock subtasks did not appear", timeout: 90000, interval: 1000 },
            );
            await saveNote(page);
        });

        await ctx.test("want: cost fields + urge log action", async () => {
            const t = u("want");
            await createNote(page, { title: t, type: "want", body: "a shiny thing" });
            await startEdit(page);
            // Fill ALL cost fields — metrics are null whenever an input is
            // unknown, so a single field yields no derived rows.
            const fields = {
                "Acquisition Cost": "1200",
                "Operating Expenses / month": "5.5",
                "Disposal Costs": "30",
                "Potential Profit / month": "10",
                Durability: "4",
            };
            for (const [label, value] of Object.entries(fields)) {
                await page.evaluate((l) => {
                    const inp = [...document.querySelectorAll("input.want-input")].find(
                        (x) => x.getAttribute("aria-label") === l,
                    );
                    inp?.focus();
                }, label);
                await page.keyboard.type(value);
            }
            await saveNote(page);
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".want-metric-label")].some(
                                (x) => x.textContent.includes("Total Cost"),
                            ),
                    ),
                { msg: "derived metrics missing after cost entry" },
            );
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button.want-log-btn")].find(
                    (x) => x.textContent.includes("Today I wanted this"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".want-log-stats")].some(
                                (x) => x.textContent.includes("1 today"),
                            ),
                    ),
                { msg: "urge log stats did not update" },
            );
        });

        await ctx.test("index: global tag index lists tagged notes", async () => {
            const t = u("index");
            await createNote(page, { title: t, type: "index", body: "" });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".index-entry").length > 0),
                { msg: "tag index has no entries (earlier specs created tags)" },
            );
        });

        await ctx.test("gridfinity: dashboard aggregates want notes", async () => {
            const t = u("gridfinity");
            await createNote(page, { title: t, type: "gridfinity", body: "" });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelectorAll(".gf-card").length >= 1 &&
                            document.querySelectorAll(".gf-summary-item").length >= 1,
                    ),
                { msg: "gridfinity dashboard empty despite existing want note" },
            );
        });

        await ctx.test("recipe: ingredient row persists", async () => {
            const t = u("recipe");
            await createNote(page, { title: t, type: "recipe", body: "a recipe body" });
            await startEdit(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".recipe-editor button")].find(
                    (x) => x.textContent.includes("+ Add Ingredient"),
                );
                b.click();
            });
            await page.waitForSelector(".ingredient-name-input", { timeout: 10000 });
            await page.type(".ingredient-name-input", "Flour");
            const amount = await page.$(".amount-input");
            if (amount) await amount.type("200");
            // A metric amount requires a valid unit — ValidateConfig rejects
            // an amount with an empty unit.
            await page.evaluate(() => {
                const sel = document.querySelector("select.unit-select:not(.non-metric-unit-select):not(.category-select)");
                if (sel) {
                    sel.value = "g";
                    sel.dispatchEvent(new Event("change", { bubbles: true }));
                }
            });
            await saveNote(page);
            const has = await page.evaluate(
                () => [...document.querySelectorAll(".ingredient-table")].some(
                    (x) => x.textContent.includes("Flour"),
                ),
            );
            assert(has, "ingredient Flour not persisted");
        });

        await ctx.test("recipe_overview: lists recipes and generates a grocery list", async () => {
            const t = u("recipe-ov");
            await createNote(page, { title: t, type: "recipe_overview", body: "" });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".recipe-select-row").length >= 1),
                { msg: "recipe overview lists no recipes" },
            );
            await page.evaluate(() => {
                document.querySelector("input.recipe-checkbox")?.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".overview-dashboard button")].find(
                            (x) => x.textContent.includes("Generate Grocery List"),
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "generate grocery list button not clickable" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            [...document.querySelectorAll(".grocery-list-current, h4")].some((x) =>
                                x.textContent.includes("Latest Grocery List"),
                            ),
                    ),
                { msg: "latest grocery list did not render", timeout: 30000 },
            );
        });

        await ctx.test("home: dashboard stats + mind dump creates a note", async () => {
            const t = u("home");
            await createNote(page, { title: t, type: "home", body: "" });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".stat-card").length >= 3),
                { msg: "home stat cards missing" },
            );
            await page.click("textarea.mind-dump-textarea");
            await page.keyboard.type(`mind dump ${u("md")}`, { delay: 20 });
            const dumpVal = await page.evaluate(
                () => document.querySelector("textarea.mind-dump-textarea")?.value || "",
            );
            assert(dumpVal.length > 0, "mind dump textarea did not register the typed text");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".home-dashboard button")].find(
                    (x) => x.textContent.includes("Dump"),
                );
                b.click();
            });
            // The dump creates a note; the recent list is capped (its count
            // does not grow once full), so assert on content: the newest
            // row shows the dump text as its body snippet.
            const dumpText = dumpVal;
            await assertEventually(
                async () =>
                    page.evaluate(
                        (txt) =>
                            [...document.querySelectorAll(".recent-note-row")].some((row) =>
                                row.textContent.includes(txt),
                            ) ||
                            (document.querySelector(".home-dashboard .success-msg")?.textContent || "")
                                .includes("Note created"),
                        dumpText,
                    ),
                { msg: "mind dump did not create a note", timeout: 30000, interval: 500 },
            );
        });

        await ctx.test("print: panel lists printable notes", async () => {
            const t = u("print");
            await createNote(page, { title: t, type: "print", body: "" });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".print-panel").length > 0),
                { msg: "print panel missing" },
            );
            const options = await page.evaluate(
                () => document.querySelectorAll(".print-panel select.note-select option").length,
            );
            assert(options >= 2, `print select should list candidates (${options})`);
        });

        await ctx.test("llm_inferencer: singleton creation + config + test connection", async () => {
            const t = u("inferencer");
            await createNote(page, { title: t, type: "llm_inferencer", body: "" });
            await assertEventually(
                async () => page.evaluate(() => document.querySelectorAll(".infx").length > 0),
                { msg: "inferencer note view missing" },
            );
            // configure the mock as an OpenAI-compatible provider
            await startEdit(page);
            await page.evaluate(() => {
                const sel = document.querySelector("select.infx-select");
                sel.value = "compatible";
                sel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await page.waitForSelector("input.infx-input.mono", { timeout: 10000 });
            await page.evaluate(() => {
                // base URL field (the first mono text input in the editor)
                const inputs = [...document.querySelectorAll(".infx input.infx-input.mono")];
                const base = inputs.find(
                    (x) => x.type === "text" && !x.closest(".infx-tier-row") && !x.closest(".infx-usage-row"),
                );
                if (base) {
                    base.focus();
                }
            });
            await page.keyboard.type(ctx.mockLLM.baseUrl);
            // big-tier model + default tier (the Test connection action
            // resolves its model from default_tier — without it there is no
            // model to test and the action errors)
            await page.evaluate(() => {
                const inp = document.querySelector(".infx-tier-row .infx-model-input");
                inp?.focus();
            });
            await page.keyboard.type("mock-big");
            await page.evaluate(() => {
                const sel = [...document.querySelectorAll("select.infx-select")].find(
                    (x) => [...x.options].some((o) => o.value === "big"),
                );
                sel.value = "big";
                sel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await saveNote(page);
            // test connection (viewer toolbar)
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const b = [...document.querySelectorAll(".infx button")].find(
                            (x) => x.textContent.includes("Test connection"),
                        );
                        if (!b || b.disabled) return false;
                        b.click();
                        return true;
                    }),
                { msg: "Test connection button not clickable" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => {
                            const info = document.querySelector(".infx-info");
                            return info && info.textContent.includes("✓");
                        },
                    ),
                { msg: "test connection did not succeed against the mock", timeout: 30000 },
            );
        });

        await ctx.test("after singleton creation the type disappears from the picker", async () => {
            await page.click(".new-btn");
            await page.waitForSelector("select.type-select", { timeout: 15000 });
            const labels = await page.evaluate(() =>
                [...document.querySelectorAll("select.type-select option")].map(
                    (x) => x.textContent.trim(),
                ),
            );
            assert(
                !labels.includes("LLM Inferencer"),
                `llm_inferencer still offered after singleton taken: ${labels}`,
            );
            await page.click(".new-btn"); // abandon draft
        });
    },
};
