// Note-type plugin system: type picker, one representative flow per type
// (checklist, task + subtasks, want, index, gridfinity, recipe, table,
// overviews, home, print), and the llm_inferencer singleton (create →
// hidden from the picker → config → test connection against the mock
// provider).

import {
    clickGlyphButton,
    createNote,
    saveNote,
    selectNoteByTitle,
    selectNoteType,
    startEdit,
    waitForNoteIndexed,
} from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

export default {
    name: "notetypes",
    async run(ctx) {
        const { page, u } = ctx;

        // Monaco mounts lazily into a fresh draft and STEALS FOCUS on mount
        // (the same gotcha createNote works around): a focus steal blurs the
        // picker input mid-interaction, which closes its dropdown and sends
        // the typing to Monaco. Wait for the mounted editor + settle before
        // touching the picker. Harmless when Monaco is already mounted.
        const waitForEditorSettled = async (p) => {
            await p
                .waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 })
                .catch(() => {});
            await new Promise((r) => setTimeout(r, 400));
        };

        // Open the searchable picker's dropdown and read the option labels.
        const openTypePicker = async (p) => {
            await waitForEditorSettled(p);
            await p.waitForSelector(".note-type-picker .note-type-input", {
                timeout: 15000,
            });
            await p.evaluate(() =>
                document
                    .querySelector(".note-type-picker .note-type-input")
                    .focus(),
            );
            await p.keyboard.press("ArrowDown");
            await p.waitForSelector(".note-type-picker .note-type-option", {
                timeout: 5000,
            });
        };
        const pickerOptionLabels = (p) =>
            p.evaluate(() =>
                [
                    ...document.querySelectorAll(
                        ".note-type-picker .note-type-option",
                    ),
                ].map((x) => x.textContent.trim()),
            );

        await ctx.test("type picker lists the registry types", async () => {
            await page.click(".new-btn");
            await openTypePicker(page);
            const labels = await pickerOptionLabels(page);
            for (const want of ["Standard Note", "Recipe", "Task", "RSS Reader", "LLM Inferencer"]) {
                assert(labels.includes(want), `type picker lacks ${want}: ${labels}`);
            }
            await page.keyboard.press("Escape");
            // abandon the draft
            await page.click(".new-btn");
        });

        await ctx.test("type picker filters options while typing and picks with Enter", async () => {
            await page.click(".new-btn");
            await waitForEditorSettled(page);
            await page.waitForSelector(".note-type-picker .note-type-input", { timeout: 15000 });
            await page.click(".note-type-picker .note-type-input");
            await page.waitForSelector(".note-type-picker .note-type-dropdown", { timeout: 5000 });
            await page.keyboard.type("recipe", { delay: 20 });
            const filtered = await pickerOptionLabels(page);
            assert(
                filtered.length >= 1 &&
                    filtered.every((l) => l.toLowerCase().includes("recipe")),
                `filter leaked non-matching options: ${filtered}`,
            );
            assert(
                filtered.includes("Recipe") && filtered.includes("Recipe Overview"),
                `filter missed the recipe types: ${filtered}`,
            );
            // Exact label match ranks first, so Enter picks "Recipe".
            await page.keyboard.press("Enter");
            await assertEventually(
                async () =>
                    page.evaluate(
                        () =>
                            document.querySelector(".note-type-picker .note-type-input")
                                ?.dataset.value === "recipe" &&
                            !document.querySelector(".note-type-picker .note-type-dropdown"),
                    ),
                { msg: "Enter did not pick the highlighted recipe type" },
            );
            // The type switch reaches the renderer before any save: the
            // recipe editor replaces the standard body editor immediately.
            await assertEventually(
                async () =>
                    page.evaluate(() => !!document.querySelector(".recipe-editor")),
                { msg: "recipe editor did not appear after picking the type" },
            );
            // abandon the draft (dirty → native confirm, auto-accepted)
            await page.click(".new-btn");
        });

        await ctx.test("type picker: ArrowDown/ArrowUp navigate and Escape restores without changing", async () => {
            const t = u("picker-keys");
            await createNote(page, { title: t, body: "picker keyboard case" });
            await startEdit(page);
            const before = await page.evaluate(
                () =>
                    document.querySelector(".note-type-picker .note-type-input")
                        ?.dataset.value || "",
            );
            assert(before === "standard", `expected standard, got "${before}"`);
            await openTypePicker(page);
            await page.keyboard.press("ArrowDown");
            await page.keyboard.press("ArrowDown");
            await page.keyboard.press("ArrowUp");
            await page.keyboard.press("Escape");
            const after = await page.evaluate(() => ({
                value:
                    document.querySelector(".note-type-picker .note-type-input")
                        ?.dataset.value || "",
                text:
                    document.querySelector(".note-type-picker .note-type-input")
                        ?.value || "",
                open: !!document.querySelector(".note-type-picker .note-type-dropdown"),
            }));
            assert(
                after.value === "standard" && !after.open,
                `Escape changed the type or left the dropdown open: ${JSON.stringify(after)}`,
            );
            assert(
                after.text === "Standard Note",
                `Escape did not restore the current label: "${after.text}"`,
            );
        });

        await ctx.test("type picker shows an empty hint when nothing matches", async () => {
            await openTypePicker(page);
            await page.keyboard.type("zzzznope", { delay: 20 });
            await page.waitForSelector(".note-type-picker .note-type-empty", {
                timeout: 5000,
            });
            const hint = await page.evaluate(
                () =>
                    document.querySelector(".note-type-picker .note-type-empty")
                        ?.textContent || "",
            );
            assert(
                hint.includes("No matching note types"),
                `unexpected empty hint: "${hint}"`,
            );
            await page.keyboard.press("Escape");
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
            // The generation job persists the subtasks server-side and its
            // broadcast re-hydrates the draft, leaving the note CLEAN — the
            // toolbar Save button is disabled for a clean note
            // (:disabled="!dirty || saving"), so a bare saveNote would wait
            // forever for an enabled button. Dirty the draft deterministically
            // first; the dirty guard also defers any later broadcast refresh,
            // so the typed text cannot be re-hydrated away before the save.
            await page.evaluate(() => {
                const ta = document.querySelector(
                    'textarea.task-textarea[placeholder="Detailed task description..."]',
                );
                ta?.focus();
            });
            await page.keyboard.type("x");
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

        await ctx.test("table: grid editing persists across save and reload", async () => {
            const t = u("table");
            await createNote(page, { title: t, type: "table", body: "a table note" });
            await startEdit(page);
            // Starter state from the registry's emptyCustomData: two columns,
            // no rows yet.
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".table-col-name-input").length === 2,
                    ),
                { msg: "table starter columns missing" },
            );
            const emptyHint = await page.evaluate(
                () => document.querySelector(".table-empty-cell")?.textContent || "",
            );
            assert(
                emptyHint.includes("No rows yet"),
                `expected empty-row hint, got: ${emptyHint}`,
            );

            // Add two rows, then fill all four cells (inputs render row-major).
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".table-toolbar button")].find(
                    (x) => x.textContent.includes("+ Row"),
                );
                b.click();
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".table-row").length === 2),
                { msg: "table rows did not appear" },
            );
            const cellInputs = await page.$$(".table-cell-input");
            assert(
                cellInputs.length === 4,
                `expected 4 cell inputs, got ${cellInputs.length}`,
            );
            const values = ["Widget", "9.99", "Gadget", "19.99"];
            for (let i = 0; i < cellInputs.length; i++) {
                await cellInputs[i].type(values[i]);
            }
            // Rename the first column. Set + input event rather than
            // triple-click + type: a re-render between the clicks can drop
            // the text selection and the typing would append instead.
            await page.evaluate(() => {
                const input = document.querySelector(".table-col-name-input");
                input.value = "Item";
                input.dispatchEvent(new Event("input", { bubbles: true }));
            });
            // A third column via the toolbar; the hint tracks the shape.
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".table-toolbar button")].find(
                    (x) => x.textContent.includes("+ Column"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const hint =
                            document.querySelector(".table-toolbar-hint")?.textContent || "";
                        return hint.includes("3 cols") && hint.includes("2 rows");
                    }),
                { msg: "toolbar hint did not update to 3 cols / 2 rows" },
            );
            await saveNote(page);
            // View mode renders the saved grid: 3 columns x 2 rows of cells.
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const cells = [...document.querySelectorAll(".table-cell-value")].map(
                            (x) => x.textContent,
                        );
                        return (
                            cells.length === 6 &&
                            ["Widget", "9.99", "Gadget", "19.99"].every((v) =>
                                cells.includes(v),
                            )
                        );
                    }),
                { msg: "saved table cells not rendered in view mode" },
            );

            // Full browser reload: the /note/<id> deep link must reopen the
            // note with the grid intact from server state.
            await page.reload({ waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (title) =>
                            document.querySelector("h2.title-display")?.textContent.trim() ===
                            title,
                        t,
                    ),
                { msg: "table note did not reopen after reload" },
            );
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const headers = [
                            ...document.querySelectorAll(".table-col-header-inner span"),
                        ].map((x) => x.textContent.trim());
                        const cells = [...document.querySelectorAll(".table-cell-value")].map(
                            (x) => x.textContent,
                        );
                        return (
                            headers.length === 3 &&
                            headers[0] === "Item" &&
                            cells.length === 6 &&
                            ["Widget", "9.99", "Gadget", "19.99"].every((v) =>
                                cells.includes(v),
                            )
                        );
                    }),
                { msg: "table grid did not survive a full reload" },
            );

            // Remove the second column: its cells go with it, everything
            // else survives, and the removal persists across save + reload.
            await startEdit(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".table-col-remove").length === 3),
                { msg: "column remove buttons missing" },
            );
            await page.evaluate(() => {
                document.querySelectorAll(".table-col-remove")[1].click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const hint =
                            document.querySelector(".table-toolbar-hint")?.textContent || "";
                        return hint.includes("2 cols") && hint.includes("2 rows");
                    }),
                { msg: "toolbar hint did not update after column removal" },
            );
            await saveNote(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const headers = [
                            ...document.querySelectorAll(".table-col-header-inner span"),
                        ].map((x) => x.textContent.trim());
                        const cells = [...document.querySelectorAll(".table-cell-value")].map(
                            (x) => x.textContent,
                        );
                        return (
                            headers.length === 2 &&
                            headers[0] === "Item" &&
                            cells.length === 4 &&
                            cells.includes("Widget") &&
                            cells.includes("Gadget") &&
                            !cells.includes("9.99") &&
                            !cells.includes("19.99")
                        );
                    }),
                { msg: "column removal did not persist after save" },
            );
            await page.reload({ waitUntil: "networkidle2" });
            await page.waitForSelector(".layout", { timeout: 15000 });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const headers = [
                            ...document.querySelectorAll(".table-col-header-inner span"),
                        ].map((x) => x.textContent.trim());
                        const cells = [...document.querySelectorAll(".table-cell-value")].map(
                            (x) => x.textContent,
                        );
                        return (
                            headers.length === 2 &&
                            cells.length === 4 &&
                            !cells.includes("9.99") &&
                            !cells.includes("19.99")
                        );
                    }),
                { msg: "column removal did not survive a full reload" },
            );
        });

        await ctx.test("table: switching a saved note's type to table shows the grid editor before saving", async () => {
            const t = u("table-switch");
            await createNote(page, { title: t, body: "plain note" });
            await startEdit(page);
            // Switch the type picker to table: the grid editor must appear
            // immediately — the renderer resolves the component from the
            // selected note's type, which the picker must keep in sync.
            await selectNoteType(page, "table");
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".table-col-name-input").length === 2,
                    ),
                { msg: "table editor did not appear after switching the type picker (before save)" },
            );
            // The starter grid is editable right away.
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".table-toolbar button")].find(
                    (x) => x.textContent.includes("+ Row"),
                );
                b.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".table-row").length === 1),
                { msg: "could not add a row right after the type switch" },
            );
            await saveNote(page);
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".table-cell-value").length === 2),
                { msg: "switched table note did not render its grid after save" },
            );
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
            await openTypePicker(page);
            const labels = await pickerOptionLabels(page);
            assert(
                !labels.includes("LLM Inferencer"),
                `llm_inferencer still offered after singleton taken: ${labels}`,
            );
            await page.keyboard.press("Escape");
            await page.click(".new-btn"); // abandon draft
        });

        // ---- deep dives: task_overview, llm_inferencer wiring, archive chat ----

        // Open the llm_inferencer singleton created above (its title is the
        // u("inferencer") of the earlier case — find it by that prefix). The
        // note fetch can fail transiently under load; the viewer's usage
        // table only renders once the server view arrived, so re-click the
        // item (a fresh selectNote refetches the detail) until it did.
        const openInferencer = async () => {
            const clickItem = () =>
                page.evaluate(() => {
                    const item = [...document.querySelectorAll(".note-item")].find((x) =>
                        (x.querySelector(".note-title")?.textContent || "").startsWith("inferencer-"),
                    );
                    if (!item) throw new Error("llm_inferencer note missing from the sidebar");
                    item.click();
                });
            const viewLoaded = () =>
                page.evaluate(() =>
                    [...document.querySelectorAll(".infx table.infx-table")].some((t) =>
                        (t.querySelector("thead")?.textContent || "").includes("This note"),
                    ),
                );
            await clickItem();
            await page.waitForSelector(".infx", { timeout: 15000 });
            for (let attempt = 0; attempt < 3 && !(await viewLoaded()); attempt++) {
                await clickItem();
                await new Promise((r) => setTimeout(r, 400));
            }
        };

        // Create a task note with the metadata the overview scoring reads
        // (status, priority, difficulty, fun, due date, time estimation).
        const createTask = async (title, cfg) => {
            await createNote(page, { title, type: "task", body: "" });
            await startEdit(page);
            await page.waitForSelector(".task-editor", { timeout: 10000 });
            await page.evaluate((c) => {
                const selects = document.querySelectorAll(".task-editor select.task-select");
                const ranges = document.querySelectorAll(".task-editor input.task-range");
                const fire = (el) => {
                    el.dispatchEvent(new Event("input", { bubbles: true }));
                    el.dispatchEvent(new Event("change", { bubbles: true }));
                };
                if (c.status) {
                    selects[0].value = c.status;
                    selects[0].dispatchEvent(new Event("change", { bubbles: true }));
                }
                ranges[0].value = String(c.priority ?? 0);
                fire(ranges[0]);
                ranges[1].value = String(c.difficulty ?? 0);
                fire(ranges[1]);
                ranges[2].value = String(c.fun ?? 0);
                fire(ranges[2]);
                if (c.due) {
                    const due = document.querySelector(".task-editor input.task-date");
                    due.value = c.due;
                    fire(due);
                }
            }, cfg);
            if (cfg.time) {
                await page.evaluate(() => {
                    document.querySelectorAll(".task-editor input.task-text")[0]?.focus();
                });
                await page.keyboard.type(cfg.time);
            }
            await saveNote(page);
        };

        // Configure all four tier models (distinct names) and bind the
        // "chat" usage to the middle tier, then save.
        const mapChatUsageToMiddle = async () => {
            await openInferencer();
            await startEdit(page);
            await page.waitForSelector(".infx-tier-row", { timeout: 10000 });
            await page.evaluate(() => {
                const models = {
                    big: "mock-big",
                    middle: "mock-middle",
                    small: "mock-small",
                    tiny: "mock-tiny",
                };
                for (const row of document.querySelectorAll(".infx-tier-row")) {
                    const label = row.querySelector(".infx-tier-name")?.textContent.trim() || "";
                    const tier = ["big", "middle", "small", "tiny"].find((t) => label.startsWith(t));
                    const inp = row.querySelector("input.infx-model-input");
                    if (inp && models[tier]) {
                        inp.value = models[tier];
                        inp.dispatchEvent(new Event("input", { bubbles: true }));
                    }
                }
            });
            await page.evaluate(() => {
                const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                    (r.querySelector(".infx-usage-label")?.textContent || "").includes("Archive Chat"),
                );
                if (!row) throw new Error("Archive Chat usage row missing");
                const mode = row.querySelector(".infx-usage-controls select.infx-select");
                mode.value = "tier";
                mode.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await page.waitForFunction(
                () => {
                    const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                        (r.querySelector(".infx-usage-label")?.textContent || "").includes("Archive Chat"),
                    );
                    return row && row.querySelectorAll(".infx-usage-controls select.infx-select").length >= 2;
                },
                { timeout: 10000 },
            );
            await page.evaluate(() => {
                const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                    (r.querySelector(".infx-usage-label")?.textContent || "").includes("Archive Chat"),
                );
                const tierSel = row.querySelectorAll(".infx-usage-controls select.infx-select")[1];
                tierSel.value = "middle";
                tierSel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                            (r.querySelector(".infx-usage-label")?.textContent || "").includes("Archive Chat"),
                        );
                        return !!row && row.textContent.includes("mock-middle");
                    }),
                { msg: "chat usage mapping did not resolve to mock-middle" },
            );
            await saveNote(page);
        };

        // Click "Reset to system defaults" in the editor and save (clears
        // every usage mapping + the default tier). The editor draft does not
        // round-trip the persisted usage bindings (the note detail merges the
        // server view over the config, and the view's array-shaped
        // usages/tiers shadow the config maps), so the reset click alone can
        // leave the draft untouched — flip the default tier first so the
        // session is guaranteed dirty and the save really persists.
        const resetUsageMappings = async () => {
            await openInferencer();
            await startEdit(page);
            await page.evaluate(() => {
                const sel = [...document.querySelectorAll(".infx select.infx-select")].find((s) =>
                    [...s.options].some((o) => o.value === "big"),
                );
                if (!sel) throw new Error("default tier select missing");
                sel.value = "big";
                sel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            await page.evaluate(() => {
                const btn = [...document.querySelectorAll(".infx button")].find((x) =>
                    x.textContent.includes("Reset to system defaults"),
                );
                if (!btn) throw new Error("Reset to system defaults button missing");
                btn.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const row = [...document.querySelectorAll(".infx-usage-row")].find((r) =>
                            (r.querySelector(".infx-usage-label")?.textContent || "").includes("Archive Chat"),
                        );
                        return (
                            !!row &&
                            row.querySelector(".infx-usage-controls select.infx-select")?.value === "none"
                        );
                    }),
                { msg: "chat usage mapping survived the reset" },
            );
            const defaultTier = await page.evaluate(() => {
                const sel = [...document.querySelectorAll(".infx select.infx-select")].find((s) =>
                    [...s.options].some((o) => o.value === "big"),
                );
                return sel ? sel.value : null;
            });
            assert(defaultTier === "", `default tier not cleared by the reset: "${defaultTier}"`);
            await saveNote(page);
        };

        // Ask the archive chat (⚡ modal) and wait for the streamed answer.
        // A failed stream (transient server hiccup) is retried once.
        const askArchiveChat = async (question) => {
            for (let attempt = 0; ; attempt++) {
                await clickGlyphButton(page, "⚡");
                await page.waitForSelector(".archive-chat-modal .chat-composer input", { timeout: 10000 });
                await page.type(".archive-chat-modal .chat-composer input", question);
                await page.click(".archive-chat-modal .ask-btn");
                const outcome = await assertEventually(
                    async () =>
                        page.evaluate(() => {
                            const answer = document.querySelector(".archive-chat-modal .turn-answer");
                            if (answer && answer.textContent.trim()) return "answer";
                            const err = document.querySelector(".archive-chat-modal .turn-error");
                            if (err && err.textContent.trim()) return "error";
                            return null;
                        }),
                    { msg: "archive chat answer did not stream", timeout: 30000 },
                );
                if (outcome === "answer") return;
                if (attempt >= 1) throw new Error("archive chat stream failed twice in a row");
                await closeArchiveChat();
            }
        };

        const closeArchiveChat = async () => {
            await page.click(".archive-chat-modal .modal-close-btn");
            await page.waitForFunction(() => !document.querySelector(".archive-chat-modal"), {
                timeout: 10000,
            });
        };

        const overviewTitle = u("task-overview");

        await ctx.test("task_overview: dashboard scores open tasks, stats, daily tasks", async () => {
            const tomorrow = new Date(Date.now() + 86400000).toISOString().slice(0, 10);
            const openDue = u("task-open-due");
            const doing = u("task-doing");
            const finished = u("task-finished");
            // one open task due tomorrow (forced by due_soon), one in
            // progress (forced by pending), one done
            await createTask(openDue, {
                status: "todo",
                priority: 9,
                difficulty: 2,
                fun: 3,
                due: tomorrow,
                time: "2h",
            });
            await createTask(doing, {
                status: "in_progress",
                priority: 5,
                difficulty: 4,
                fun: -1,
                time: "30m",
            });
            await createTask(finished, { status: "done", priority: 1, difficulty: 1, fun: 0 });

            // REAL APP BUG cleanup (pkg/notetype/task/task.go SaveConfig):
            // saving a task with a preset completed_at swaps the
            // completed_at/pending_does_not_force_daily_inclusion INSERT
            // args, storing the completion timestamp into the pending bool
            // column. The earlier "task: quick status + LLM-generated
            // subtasks" case triggers exactly that (quick status done, then
            // an editor save), and task_overview's loadAllTasks scan fails
            // on the poisoned row — the whole dashboard view build errors
            // out. Delete that fixture note (the only u("task")-shaped
            // sidebar title that is not one of ours) so the dashboard under
            // test sees only well-formed tasks.
            const fixtureTitle = await page.evaluate(
                (mine) => {
                    const titles = [...document.querySelectorAll(".note-item .note-title")].map((x) =>
                        x.textContent.trim(),
                    );
                    return (
                        titles.find((t) => /^task-[^-]+-\d+$/.test(t) && !mine.includes(t)) || null
                    );
                },
                [openDue, doing, finished],
            );
            if (fixtureTitle) {
                await selectNoteByTitle(page, fixtureTitle);
                await page.evaluate(() => {
                    const btn = [...document.querySelectorAll("button.btn-danger")].find(
                        (x) => x.textContent.trim() === "Delete" && !x.closest(".modal-overlay"),
                    );
                    btn.click();
                });
                await page.waitForSelector(".modal-overlay .modal", { timeout: 10000 });
                await page.evaluate(() => {
                    const btn = [...document.querySelectorAll(".modal-overlay .modal button.btn-danger")].find(
                        (x) => x.textContent.trim() === "Delete",
                    );
                    btn.click();
                });
                await assertEventually(
                    async () =>
                        page.evaluate(
                            (t) =>
                                ![...document.querySelectorAll(".note-item .note-title")].some(
                                    (x) => x.textContent.trim() === t,
                                ),
                            fixtureTitle,
                        ),
                    { msg: "poisoned task fixture note did not disappear after delete" },
                );
            }

            const overviewId = await createNote(page, { title: overviewTitle, type: "task_overview", body: "" });
            // The create response can land before the plugin view is part of
            // the note detail (the dashboard renders zeros until it arrives)
            // and the detail fetch can fail transiently — re-select (a fresh
            // selectNote refetches) until the stats reflect the 3 tasks.
            await page.waitForSelector(".overview-dashboard", { timeout: 15000 });
            const readStats = () =>
                page.evaluate(() => {
                    const out = {};
                    for (const card of document.querySelectorAll(".overview-dashboard .stat-card")) {
                        out[(card.querySelector(".stat-label")?.textContent || "").trim()] = (
                            card.querySelector(".stat-number")?.textContent || ""
                        ).trim();
                    }
                    return out;
                });
            let stats = await readStats();
            for (let attempt = 0; attempt < 8 && stats["Total"] !== "3"; attempt++) {
                await selectNoteByTitle(page, overviewTitle);
                await new Promise((r) => setTimeout(r, 300));
                stats = await readStats();
            }
            if (stats["Total"] !== "3") {
                // diagnostics: is the plugin view missing server-side?
                const probe = await page.evaluate(
                    async (id) => {
                        const r = await fetch(`/notes/${id}`, { credentials: "include" });
                        const j = await r.json().catch(() => ({}));
                        return {
                            hasView: !!j.plugin?.view,
                            stats: j.plugin?.view?.stats || null,
                            tasks: (j.plugin?.view?.tasks || []).length,
                        };
                    },
                    overviewId,
                );
                assert(
                    false,
                    `task overview stats expected Total 3, got ${JSON.stringify(stats)}; detail probe: ${JSON.stringify(probe)}`,
                );
            }
            assert(stats["To Do"] === "1", `stats To Do expected 1, got "${stats["To Do"]}"`);
            assert(stats["In Progress"] === "1", `stats In Progress expected 1, got "${stats["In Progress"]}"`);
            assert(stats["Done"] === "1", `stats Done expected 1, got "${stats["Done"]}"`);

            // daily tasks: the two forced open tasks (done ones never score)
            const daily = await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const cards = [...document.querySelectorAll(".daily-task-card")];
                        return cards.length === 2
                            ? cards.map((c) => c.textContent.replace(/\s+/g, " ").trim())
                            : null;
                    }),
                { msg: "daily tasks did not settle on the two forced open tasks" },
            );
            assert(daily.some((c) => c.includes(openDue)), `daily tasks missing ${openDue}: ${daily}`);
            assert(daily.some((c) => c.includes(doing)), `daily tasks missing ${doing}: ${daily}`);
            assert(!daily.some((c) => c.includes(finished)), `done task ${finished} must not be a daily task`);

            // scored open tasks (editor-only section): done excluded, ranked,
            // with the forced-inclusion badges
            await startEdit(page);
            const cards = await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const els = [...document.querySelectorAll(".score-preview-card")];
                        return els.length === 2
                            ? els.map((c) => c.textContent.replace(/\s+/g, " ").trim())
                            : null;
                    }),
                { msg: "open task score preview did not list exactly the two open tasks" },
            );
            assert(
                cards[0].includes(openDue) && cards[1].includes(doing),
                `score ranking wrong: ${cards.join(" | ")}`,
            );
            assert(
                cards.some((c) => c.includes("Due ≤ 3d")),
                `due-soon force badge missing: ${cards.join(" | ")}`,
            );
            assert(
                cards.some((c) => c.includes("Pending")),
                `pending force badge missing: ${cards.join(" | ")}`,
            );
            assert(!cards.some((c) => c.includes(finished)), `done task ${finished} leaked into the open scores`);
            // nothing was changed in the editor — leave without saving
        });

        await ctx.test("task_overview: lazy children + child type defaults to task", async () => {
            // a fresh select resets the lazy-children state
            await selectNoteByTitle(page, overviewTitle);
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const lazyBtn = [...document.querySelectorAll("button")].some((b) =>
                            b.textContent.includes("Load children"),
                        );
                        const autoLoaded = [...document.querySelectorAll(".chat-status")].some((c) =>
                            c.textContent.includes("No replies yet"),
                        );
                        return lazyBtn && !autoLoaded;
                    }),
                { msg: "task_overview did not defer children loading (Load children button missing)" },
            );
            await page.evaluate(() => {
                const btn = [...document.querySelectorAll("button")].find((x) =>
                    x.textContent.includes("Load children"),
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        [...document.querySelectorAll(".chat-status")].some((c) =>
                            c.textContent.includes("No replies yet"),
                        ),
                    ),
                { msg: "children list did not load after clicking Load children" },
            );

            // the reply composer creates a child; the registry default for
            // task_overview children is the "task" type
            const child = u("ov-child");
            await page.type("input.composer-title", child);
            await page.type("textarea.composer-textarea", "child body under the overview");
            await page.evaluate(() => {
                const btn = [...document.querySelectorAll("button.composer-send")].find(
                    (x) => x.textContent.trim() === "Send",
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child")].some((m) =>
                                m.textContent.includes(t),
                            ),
                        child,
                    ),
                { msg: "composer child did not appear in the feed" },
            );
            await page.evaluate((t) => {
                const msg = [...document.querySelectorAll(".chat-message-child")].find((m) =>
                    m.textContent.includes(t),
                );
                msg.querySelector("span.message-author.clickable")?.click();
            }, child);
            await assertEventually(
                async () =>
                    page.evaluate(
                        (t) => document.querySelector("h2.title-display")?.textContent.trim() === t,
                        child,
                    ),
                { msg: "child note did not open from the feed" },
            );
            // the child renders the task note type (defaultChildType: task)
            await assertEventually(
                async () =>
                    page.evaluate(() => document.querySelectorAll(".task-editor .quick-status-btn").length >= 3),
                { msg: "child note does not render the task type" },
            );
            await startEdit(page);
            const childType = await page.evaluate(
                () =>
                    document.querySelector(".note-type-picker .note-type-input")
                        ?.dataset.value || "",
            );
            assert(childType === "task", `child type picker expected "task", got "${childType}"`);
            // nothing changed in the editor — leave without saving
        });

        await ctx.test("llm_inferencer: chat usage mapping routes archive chat remotely", async () => {
            await mapChatUsageToMiddle();

            // ask through the archive chat — the mapped tier serves the answer
            await askArchiveChat("What is the shiny thing about?");
            const routing = await page.evaluate(
                () => document.querySelector(".archive-chat-modal .turn-routing")?.textContent.trim() || "",
            );
            assert(
                routing.includes("mock-middle"),
                `archive chat not routed through the mapped tier: "${routing}"`,
            );
            await closeArchiveChat();

            // the call-stats ledger recorded the call: usage chat, mapped
            // model, remote routing
            await openInferencer();
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const tbl = [...document.querySelectorAll(".infx table.infx-table")].find((t) =>
                            (t.querySelector("thead")?.textContent || "").includes("Routed"),
                        );
                        if (!tbl) return false;
                        return [...tbl.querySelectorAll("tbody tr")].some((r) => {
                            const txt = r.textContent.replace(/\s+/g, " ");
                            return (
                                txt.includes("Archive Chat") &&
                                txt.includes("remote") &&
                                txt.includes("mock-middle")
                            );
                        });
                    }),
                { msg: "ledger row for the remote archive-chat call missing", timeout: 20000 },
            );
        });

        await ctx.test("llm_inferencer: API key is write-only (never echoed)", async () => {
            await openInferencer();
            await startEdit(page);
            await page.waitForSelector(".infx-key-row input[type=password]", { timeout: 10000 });
            await page.click(".infx-key-row input[type=password]");
            await page.type(".infx-key-row input[type=password]", "sk-e2e-write-only-key");
            await saveNote(page);

            // the viewer reports a key is stored…
            await openInferencer();
            await assertEventually(
                async () =>
                    page.evaluate(() =>
                        [...document.querySelectorAll(".infx .infx-badge")].some((b) =>
                            b.textContent.trim() === "API key stored",
                        ),
                    ),
                { msg: "API key stored badge missing after save" },
            );
            // …but re-opening the editor never echoes the value back
            await startEdit(page);
            const keyState = await page.evaluate(() => {
                const inp = document.querySelector(".infx-key-row input[type=password]");
                return { value: inp?.value ?? "", placeholder: inp?.placeholder ?? "" };
            });
            assert(keyState.value === "", `API key echoed back into the editor: "${keyState.value}"`);
            assert(
                keyState.placeholder.includes("Key stored"),
                `key placeholder should say the key is stored: "${keyState.placeholder}"`,
            );
            // nothing changed in the editor — leave without saving
        });

        await ctx.test("llm_inferencer: clear_stats wipes the call ledger", async () => {
            await openInferencer();
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const btn = [...document.querySelectorAll(".infx button")].find((b) =>
                            b.textContent.includes("Clear statistics"),
                        );
                        return !!btn && !btn.disabled;
                    }),
                { msg: "Clear statistics button not enabled (no stats recorded?)" },
            );
            await page.evaluate(() => {
                const btn = [...document.querySelectorAll(".infx button")].find((b) =>
                    b.textContent.includes("Clear statistics"),
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const infx = document.querySelector(".infx");
                        const strip = document.querySelector(".infx-stats-strip");
                        const ledgerTable = [...document.querySelectorAll(".infx table.infx-table")].some((t) =>
                            (t.querySelector("thead")?.textContent || "").includes("Routed"),
                        );
                        const clearedBtn = [...document.querySelectorAll(".infx button")].find((b) =>
                            b.textContent.includes("Clear statistics"),
                        );
                        return (
                            !strip &&
                            !ledgerTable &&
                            clearedBtn?.disabled &&
                            (infx?.textContent || "").includes("No LLM calls recorded yet")
                        );
                    }),
                { msg: "ledger did not drop to zero after clear_stats" },
            );
        });

        await ctx.test("llm_inferencer: reset to system defaults clears usage mappings", async () => {
            await resetUsageMappings();
            // the viewer shows the per-usage config defaults again
            await openInferencer();
            await assertEventually(
                async () =>
                    page.evaluate(() => {
                        const tbl = [...document.querySelectorAll(".infx table.infx-table")].find((t) =>
                            (t.querySelector("thead")?.textContent || "").includes("This note"),
                        );
                        if (!tbl) return false;
                        const row = [...tbl.querySelectorAll("tbody tr")].find((r) =>
                            r.textContent.includes("Archive Chat"),
                        );
                        return (
                            !!row &&
                            row.textContent.includes("—") &&
                            row.textContent.includes("system default")
                        );
                    }),
                { msg: "viewer does not show the system defaults after the reset" },
            );
        });

        await ctx.test("archive chat: remote routing excludes high-private notes, local includes them", async () => {
            const kw = u("quibblax");
            const question = `What happens during the ${kw} ritual?`;
            const privateTitle = u("secret-ledger");
            const publicTitle = u("public-briefing");
            // a public twin with the same keyword guarantees non-empty
            // sources — the modal renders the private-excluded notice only
            // when the turn has sources
            const publicID = await createNote(page, {
                title: publicTitle,
                body: `Public briefing: the ${kw} ritual needs a silver needle under moonlight.`,
            });
            const privateID = await createNote(page, {
                title: privateTitle,
                body: `Secret ledger: the ${kw} ritual hides the sapphire pin location.`,
            });
            await page.evaluate(() => {
                const btn = [...document.querySelectorAll("button.pin-editor-btn")].find((x) =>
                    x.textContent.includes("🔒"),
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    page.evaluate(
                        () => document.querySelectorAll(".note-item.active .pin-indicator.private-lock").length > 0,
                    ),
                { msg: "high-private lock badge missing after the 🔒 toggle" },
            );

            // Save returns before vss_index finishes. Wait for both exact jobs
            // so local retrieval cannot race initial index creation.
            await waitForNoteIndexed(page, publicID);
            await waitForNoteIndexed(page, privateID);

            // remote provider routing (chat mapped above): the private note
            // is excluded from the context and reported as such
            await mapChatUsageToMiddle();
            await askArchiveChat(question);
            const remote = await page.evaluate(
                (pt) => ({
                    excluded: document.querySelector(".archive-chat-modal .turn-private-note")?.textContent.trim() || "",
                    routing: document.querySelector(".archive-chat-modal .turn-routing")?.textContent.trim() || "",
                    citesPrivate: [...document.querySelectorAll(".archive-chat-modal .source-chip")].some((c) =>
                        c.textContent.includes(pt),
                    ),
                }),
                privateTitle,
            );
            assert(
                /🔒\s*\d+\s*private notes? excluded/.test(remote.excluded),
                `private-excluded notice missing from the sources header: "${remote.excluded}"`,
            );
            assert(!remote.citesPrivate, "the high-private note leaked into the remote chat sources");
            assert(
                remote.routing.includes("mock-middle"),
                `expected remote provider routing, got "${remote.routing}"`,
            );
            await closeArchiveChat();

            // reset to system defaults → config routing → the note is included
            await resetUsageMappings();
            await askArchiveChat(question);
            const local = await page.evaluate(
                (pt) => {
                    const chips = [...document.querySelectorAll(".archive-chat-modal .source-chip")];
                    const privateChip = chips.find((c) => c.textContent.includes(pt));
                    return {
                        excluded: !!document.querySelector(".archive-chat-modal .turn-private-note"),
                        routing: document.querySelector(".archive-chat-modal .turn-routing")?.textContent.trim() || "",
                        hasPrivate: !!privateChip,
                        locked: !!privateChip?.querySelector(".source-lock"),
                    };
                },
                privateTitle,
            );
            assert(
                local.hasPrivate && local.locked,
                "the high-private note is missing from the local chat sources",
            );
            assert(!local.excluded, "private-excluded notice should be gone on local routing");
            assert(
                local.routing.includes("config"),
                `expected config (local) routing after the reset, got "${local.routing}"`,
            );
            await closeArchiveChat();
        });
    },
};
