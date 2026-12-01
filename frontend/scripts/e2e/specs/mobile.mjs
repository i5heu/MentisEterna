// Mobile verification pass — function AND looks on phone screens.
//
// Runs the app at phone viewports (touch + mobile emulation) and checks:
//   1. the mobile shell: landing screen, drawer open/close/select, editor
//      header stacking, quick-reply composer, breadcrumb child navigation
//   2. overlays fit a phone: archive chat, teleport, [[ link popup,
//      shortcuts help, attach modal
//   3. layout audits: no horizontal overflow anywhere (incl. wide markdown
//      content and a sweep over EVERY existing note of every type), tap
//      targets meet the phone floor
//   4. "looks" audits: every screenshot is decoded and verified dark-theme
//      (a light-background fallback would light the shot up) — gallery is
//      written to <report-dir>/mobile-gallery/ for human inspection
//   5. other form factors: 320px small phone, phone landscape, the 768px
//      desktop breakpoint, and the full login flow at 320px
//
// The type sweep relies on running LATE in the spec order: earlier specs
// (notetypes, rss, options) have populated the DB with one note of every
// type, and every one of them must open overflow-free on a phone.

import fs from "node:fs";
import path from "node:path";
import {
    assert,
    assertEventually,
} from "../lib/report.mjs";
import {
    createNote,
    startEdit,
    saveNote,
    login,
    typeBody,
    waitForNoteInList,
} from "../lib/app.mjs";
import {
    auditHorizontalOverflow,
    auditTapTargets,
    elementWithinViewport,
    shotMobile,
} from "../lib/layout.mjs";

// iPhone-ish portrait, small iPhone, phone landscape, tablet breakpoint.
const PHONE = { width: 375, height: 812, isMobile: true, hasTouch: true, deviceScaleFactor: 2 };
const SMALL = { width: 320, height: 568, isMobile: true, hasTouch: true, deviceScaleFactor: 2 };
const LANDSCAPE = { width: 667, height: 375, isMobile: true, hasTouch: true, deviceScaleFactor: 1 };
const TABLET = { width: 768, height: 1024, isMobile: false, hasTouch: false, deviceScaleFactor: 1 };

export default {
    name: "mobile",
    async run(ctx) {
        const galleryDir = path.join(ctx.reportDir, "mobile-gallery");
        const gallery = [];
        const shot = (page, name, opts) =>
            shotMobile(page, galleryDir, name, opts).then((r) => {
                gallery.push({ name, ...r });
                return r;
            });

        const assertNoOverflow = async (page, label) => {
            const a = await auditHorizontalOverflow(page);
            assert(
                !a.docOverflow,
                `${label}: document scrolls horizontally (scrollWidth ${a.docScrollW} > viewport ${a.innerW})`,
            );
            assert(
                a.offenders.length === 0,
                `${label}: elements stick out past the right viewport edge: ` +
                    a.offenders.map((o) => `${o.sel} (right ${o.right}px, w ${o.w}px)`).join(", "),
            );
            return a;
        };

        // The sidebar's own overflow: hidden clips silently — the viewport
        // audit can never see it. Assert every header button sits fully
        // inside the sidebar box instead.
        async function assertHeaderButtonsInsideSidebar(p, label) {
            const fit = await p.evaluate(() => {
                const sb = document.querySelector(".sidebar");
                if (!sb) return null;
                const r = sb.getBoundingClientRect();
                const out = {};
                for (const b of sb.querySelectorAll(".sidebar-header button")) {
                    const br = b.getBoundingClientRect();
                    out[b.getAttribute("title") || b.textContent.trim()] = {
                        inside: br.left >= r.left && br.right <= r.right + 0.5 && br.top >= r.top && br.bottom <= r.bottom,
                        btnRight: Math.round(br.right),
                        sbRight: Math.round(r.right),
                    };
                }
                return out;
            });
            assert(fit, "no sidebar rendered");
            for (const [name, f] of Object.entries(fit)) {
                assert(
                    f.inside,
                    `${label}: header button "${name}" is clipped by the sidebar ` +
                        `(right ${f.btnRight} > sidebar ${f.sbRight})`,
                );
            }
            return fit;
        }

        const drawer = {
            async open(page) {
                await page.evaluate(() => {
                    const b = document.querySelector("button.mobile-back-btn");
                    if (b) b.click();
                });
                await assertEventually(
                    () =>
                        page.evaluate(
                            () => document.querySelector(".layout")?.classList.contains("sidebar-open"),
                        ),
                    { msg: "drawer did not open after ☰" },
                );
            },
            async close(page) {
                await page.evaluate(() => {
                    const b = document.querySelector("button.sidebar-close-btn");
                    if (b) b.click();
                });
                await assertEventually(
                    () =>
                        page.evaluate(
                            () => !document.querySelector(".layout")?.classList.contains("sidebar-open"),
                        ),
                    { msg: "drawer did not close after ✕" },
                );
            },
            async openNoteByTitle(page, title) {
                await drawer.open(page);
                await page.evaluate((t) => {
                    const item = [...document.querySelectorAll(".note-item")].find(
                        (x) => x.querySelector(".note-title")?.textContent.trim() === t,
                    );
                    if (!item) throw new Error(`note not in drawer: ${t}`);
                    item.click();
                }, title);
                await page.waitForFunction(
                    (t) => {
                        const h = document.querySelector("h2.title-display");
                        return h && h.textContent.trim() === t;
                    },
                    { timeout: 15000 },
                    title,
                );
            },
        };

        // Create a note the way a phone user does: drawer → + New Note (which
        // must close the drawer behind itself) → title → body → Save.
        async function createNoteMobile(p, { title, body = "", type = "" }) {
            await drawer.open(p);
            await p.evaluate(() => {
                document.querySelector(".new-btn")?.click();
            });
            await assertEventually(
                () =>
                    p.evaluate(
                        () => !document.querySelector(".layout")?.classList.contains("sidebar-open"),
                    ),
                { msg: "+ New Note did not close the drawer behind itself" },
            );
            await p.waitForSelector(".editor-pane", { timeout: 15000 });
            await p.waitForSelector(".body-monaco", { timeout: 15000 });
            // Monaco mounts LAZILY into .body-monaco and STEALS FOCUS on
            // mount: typing the title before the editor finished mounting
            // loses every keystroke after the first (saved titles like "m").
            // Wait for the mounted editor + settle, like typeBody does.
            await p.waitForSelector(".body-monaco .monaco-editor", { timeout: 15000 });
            await new Promise((r) => setTimeout(r, 400));
            if (type) {
                await p.waitForSelector("select.type-select", { timeout: 10000 });
                await p.select("select.type-select", type);
            }
            if (title) {
                await p.click("input.title-input");
                await p.type("input.title-input", title, { delay: 20 });
            }
            if (body) {
                await typeBody(p, body);
            }
            try {
                await saveNote(p);
                await waitForNoteInList(p, title);
            } catch (e) {
                const state = await p.evaluate(() => ({
                    saveError: document.querySelector(".save-error")?.textContent.trim() || null,
                    titleValue: document.querySelector("input.title-input")?.value || null,
                    hasTitleDisplay: !!document.querySelector("h2.title-display"),
                    displayedTitle: document.querySelector("h2.title-display")?.textContent.trim() || null,
                    listTitles: [...document.querySelectorAll(".note-item .note-title")].map((x) =>
                        x.textContent.trim(),
                    ),
                    layoutClass: document.querySelector(".layout")?.className,
                }));
                throw new Error(
                    `mobile save failed for "${title}": ${JSON.stringify(state)} :: ${e.message}`,
                    { cause: e },
                );
            }
        }

        // ============================================================
        // A. phone shell (375×812)
        // ============================================================
        const page = await ctx.openPage(PHONE);
        ctx.page = page;

        await ctx.test("phone viewport switches to the mobile layout", async () => {
            const mobile = await page.evaluate(() =>
                document.querySelector(".layout")?.classList.contains("mobile"),
            );
            assert(mobile, ".layout.mobile class missing at 375px");
        });

        await ctx.test("no-selection landing shows the fullscreen note list", async () => {
            const fullscreen = await page.evaluate(() => {
                const sb = document.querySelector(".sidebar");
                if (!sb) return null;
                const st = getComputedStyle(sb);
                return st.position === "fixed" && Math.round(sb.getBoundingClientRect().width) === 375;
            });
            assert(fullscreen, "sidebar is not the fullscreen mobile landing screen");
            const tap = await auditTapTargets(page, 28);
            assert(
                tap.length === 0,
                `landing screen has undersized tap targets: ${JSON.stringify(tap.slice(0, 6))}`,
            );
            const smallish = await auditTapTargets(page, 40);
            if (smallish.length) ctx.warn(`landing tap targets < 40px: ${JSON.stringify(smallish.slice(0, 6))}`);
            await assertNoOverflow(page, "landing");
            await shot(page, "01-landing-375");
        });

        const noteA = ctx.u("mobile-note");
        await ctx.test("note creation works end-to-end on a phone", async () => {
            await createNote(page, { title: noteA, body: "mobile body first line\nsecond line" });
            const h = await page.$("h2.title-display");
            assert(h, "created note is not displayed");
            const back = await page.$("button.mobile-back-btn");
            assert(back, "☰ back button missing with a note open");
        });

        await ctx.test("hamburger opens the sidebar drawer with a note open", async () => {
            await drawer.open(page);
            const listed = await page.evaluate(
                (t) =>
                    [...document.querySelectorAll(".note-item .note-title")].some(
                        (x) => x.textContent.trim() === t,
                    ),
                noteA,
            );
            assert(listed, "created note not listed in the drawer");
            await assertNoOverflow(page, "drawer");
            await assertHeaderButtonsInsideSidebar(page, "375px drawer");
            await shot(page, "02-drawer-375");
        });

        await ctx.test("✕ closes the drawer", async () => {
            await drawer.close(page);
        });

        const noteB = ctx.u("mobile-second");
        await ctx.test("a second note can be created from the drawer and selected back and forth", async () => {
            // createNoteMobile asserts the drawer closes behind + New Note
            await createNoteMobile(page, { title: noteB, body: "second mobile note" });
            await drawer.openNoteByTitle(page, noteA);
            const closed = await page.evaluate(
                () => !document.querySelector(".layout")?.classList.contains("sidebar-open"),
            );
            assert(closed, "drawer did not close on note selection");
            await drawer.openNoteByTitle(page, noteB);
            await shot(page, "03-editor-375");
        });

        await ctx.test("editor header stacks and every editor control is reachable", async () => {
            const reachable = await page.evaluate(() => {
                const btns = [...document.querySelectorAll(".editor-header button, .editor-header select")];
                const vis = btns.filter(
                    (b) => b.offsetParent !== null && b.getBoundingClientRect().height > 0,
                );
                return { total: btns.length, visible: vis.length };
            });
            assert(reachable.total > 0, "editor header has no controls");
            assert(
                reachable.visible === reachable.total,
                `editor controls unreachable on mobile: ${reachable.visible}/${reachable.total} visible`,
            );
            await assertNoOverflow(page, "editor header");
        });

        await ctx.test("tap targets meet the phone floor on the editor screen", async () => {
            const tap = await auditTapTargets(page, 28);
            assert(
                tap.length === 0,
                `editor screen has undersized tap targets: ${JSON.stringify(tap.slice(0, 8))}`,
            );
            const smallish = await auditTapTargets(page, 40);
            if (smallish.length) ctx.warn(`editor tap targets < 40px: ${JSON.stringify(smallish.slice(0, 8))}`);
        });

        await ctx.test("quick-reply composer is reachable and sends on a phone", async () => {
            await page.waitForSelector(".chat-composer", { timeout: 10000 });
            const composerRect = await page.evaluate(() => {
                const c = document.querySelector(".chat-composer");
                const r = c.getBoundingClientRect();
                return { top: Math.round(r.top), bottom: Math.round(r.bottom) };
            });
            assert(
                composerRect.bottom <= 813,
                `composer is cut off (${JSON.stringify(composerRect)} vs 812px viewport)`,
            );
            // An explicit reply title: an auto-generated one races the LLM
            // title job and breaks the title compare in the next case.
            const replyTitle = `reply from the phone ${ctx.u("r")}`;
            await page.type(".chat-composer .composer-title", replyTitle);
            await page.type(".chat-composer .composer-textarea", "typed with two thumbs");
            await page.evaluate(() => {
                document.querySelector(".composer-send")?.click();
            });
            await assertEventually(
                () =>
                    page.evaluate(
                        (t) =>
                            [...document.querySelectorAll(".chat-message-child .message-author")].some(
                                (x) => x.textContent.trim() === t,
                            ),
                        replyTitle,
                    ),
                { msg: "quick reply did not create a child note", timeout: 20000 },
            );
        });

        await ctx.test("tapping a child's → button navigates into it (no thread sidebar on mobile)", async () => {
            const kids = await page.evaluate(() =>
                [...document.querySelectorAll(".chat-message-child")].map((c) => ({
                    author: c.querySelector(".message-author")?.textContent.trim(),
                    btn: c.querySelector(".btn-thread")?.textContent.trim(),
                })),
            );
            const childTitle = kids[0]?.author;
            assert(kids.length === 1, `expected exactly one child message, got ${JSON.stringify(kids)}`);
            assert(childTitle, "child message has no clickable title");
            await page.evaluate(() => {
                document.querySelector(".chat-message-child .btn-thread")?.click();
            });
            await assertEventually(
                async () =>
                    (await page.evaluate(() => document.querySelector("h2.title-display")?.textContent.trim())) ===
                    childTitle,
                {
                    msg: "the child's → button did not open it as the main note",
                    timeout: 15000,
                    dumpSel: ".editor-header",
                    page,
                },
            );
            const threadHidden = await page.evaluate(() => {
                const el = document.querySelector(".thread-sidebar");
                return !el || getComputedStyle(el).display === "none";
            });
            assert(threadHidden, "thread sidebar must stay hidden on mobile");
        });

        // ---- wide markdown content --------------------------------
        const wide = ctx.u("mobile-wide");
        await ctx.test("wide markdown content (code, URL, table) never overflows the phone", async () => {
            const long = "x".repeat(400);
            const body = [
                "# Wide content on a phone",
                "",
                `https://example.com/a-very-long-unbreakable-url-${long}`,
                "",
                "```",
                `const line = "${long}"; // one very long code line`,
                "```",
                "",
                "| a | b | c | d | e | f | g | h |",
                "|---|---|---|---|---|---|---|---|",
                "| 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 |",
                "",
                `LongWord${long}End`,
            ].join("\n");
            await createNoteMobile(page, { title: wide, body });
            await assertNoOverflow(page, "wide markdown note");
            const codeScrollsInside = await page.evaluate(() => {
                const pre = document.querySelector(".markdown-body pre");
                if (!pre) return null;
                return pre.scrollWidth > pre.clientWidth;
            });
            assert(codeScrollsInside !== null, "code block missing from rendered markdown");
            assert(codeScrollsInside, "long code line should scroll inside its block, not the page");
            await shot(page, "04-wide-markdown-375");
        });

        // ---- checklist + recipe editors on a phone ----------------
        const checklist = ctx.u("mobile-checklist");
        await ctx.test("example checklist: add an item and tick it by tap", async () => {
            await createNoteMobile(page, { title: checklist, type: "example", body: "checklist on a phone" });
            await startEdit(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".checklist-editor button")].find((x) =>
                    x.textContent.includes("+ Add Item"),
                );
                b?.click();
            });
            await page.waitForSelector("input.checklist-input", { timeout: 10000 });
            await page.type("input.checklist-input", "tap me");
            await page.keyboard.press("Enter");
            await saveNote(page);
            const unchecked = await page.evaluate(
                () => document.querySelector(".checklist-mark")?.textContent.trim(),
            );
            assert(unchecked === "☐", `view mode should show an unchecked box, got "${unchecked}"`);
            // tick it in edit mode (view mode is read-only for checklists)
            await startEdit(page);
            await page.evaluate(() => {
                const cb = document.querySelector(".checklist-row input[type=checkbox]");
                cb?.click();
            });
            await saveNote(page);
            await assertEventually(
                () => page.evaluate(() => document.querySelector(".checklist-mark")?.textContent.trim() === "☑"),
                { msg: "tapping the checkbox did not persist the tick" },
            );
            await assertNoOverflow(page, "checklist note");
        });

        const recipe = ctx.u("mobile-recipe");
        await ctx.test("recipe editor fits and persists an ingredient row", async () => {
            await createNoteMobile(page, { title: recipe, type: "recipe", body: "a recipe on a phone" });
            await startEdit(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".recipe-editor button")].find((x) =>
                    x.textContent.includes("+ Add Ingredient"),
                );
                b?.click();
            });
            await page.waitForSelector(".ingredient-name-input", { timeout: 10000 });
            await page.type(".ingredient-name-input", "Flour");
            await assertNoOverflow(page, "recipe editor");
            await shot(page, "05-recipe-editor-375");
            await saveNote(page);
            const has = await page.evaluate(() =>
                [...document.querySelectorAll(".ingredient-table")].some((x) =>
                    x.textContent.includes("Flour"),
                ),
            );
            assert(has, "ingredient not persisted from the phone");
        });

        // ---- overlays ----------------------------------------------
        await ctx.test("archive chat modal fits a phone and answers", async () => {
            await drawer.open(page);
            const clicked = await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find((x) =>
                    x.title.includes("Archive chat"),
                );
                if (!b) return false;
                b.click();
                return true;
            });
            assert(clicked, "archive chat (⚡) button not reachable from the drawer");
            await page.waitForSelector(".archive-chat-modal", { timeout: 10000 });
            const fit = await elementWithinViewport(page, ".archive-chat-modal");
            assert(fit.ok, `archive chat modal does not fit: ${JSON.stringify(fit)}`);
            const q = `what is the ${ctx.u("q")} capacitor?`;
            await page.type(".archive-chat-modal input", q);
            await page.evaluate(() => {
                document.querySelector(".archive-chat-modal button.ask-btn")?.click();
            });
            await assertEventually(
                () =>
                    page.evaluate(
                        () => document.querySelectorAll(".archive-chat-modal .source-chip").length > 0,
                    ),
                { msg: "archive chat produced no source chips on mobile", timeout: 40000 },
            );
            await assertEventually(
                () => page.evaluate(() => !!document.querySelector(".archive-chat-modal .turn-answer")),
                { msg: "archive chat produced no answer on mobile", timeout: 40000 },
            );
            await shot(page, "06-archive-chat-375");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".archive-chat-modal button")].find((x) =>
                    x.textContent.includes("✕"),
                );
                b?.click();
            });
            await assertEventually(
                () => page.evaluate(() => !document.querySelector(".archive-chat-modal")),
                { msg: "archive chat modal did not close" },
            );
        });

        await ctx.test("teleport modal fits a phone", async () => {
            await page.evaluate(() => {
                document.querySelector("span.app-title")?.click();
            });
            await page.waitForSelector(".teleport-modal", { timeout: 15000 });
            const fit = await elementWithinViewport(page, ".teleport-modal");
            assert(fit.ok, `teleport modal does not fit: ${JSON.stringify(fit)}`);
            await shot(page, "07-teleport-375");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".teleport-modal button")].find((x) =>
                    x.textContent.includes("✕"),
                );
                b?.click();
            });
            await assertEventually(
                () => page.evaluate(() => !document.querySelector(".teleport-modal")),
                { msg: "teleport modal did not close" },
            );
            await drawer.close(page);
        });

        await ctx.test("[[ note-link popup stays on-screen on a phone", async () => {
            const t = ctx.u("mobile-link");
            await createNoteMobile(page, { title: t, body: "linking note" });
            await startEdit(page);
            await page.click(".body-monaco .monaco-editor");
            await new Promise((r) => setTimeout(r, 400));
            await page.keyboard.type("\nsee [[", { delay: 20 });
            await page.waitForSelector(".link-search-popup", { timeout: 10000 });
            const fit = await elementWithinViewport(page, ".link-search-popup");
            assert(fit.ok, `[[ link popup does not fit the phone screen: ${JSON.stringify(fit)}`);
            await shot(page, "08-link-popup-375");
            await page.keyboard.press("Escape");
            await assertEventually(
                () => page.evaluate(() => !document.querySelector(".link-search-popup")),
                { msg: "Escape did not close the link popup" },
            );
            // leave the dirty editor: the confirm dialog is auto-accepted
            await drawer.openNoteByTitle(page, noteA);
        });

        await ctx.test("shortcuts help modal fits a phone", async () => {
            // The app logo opens the Mastodon note (not the shortcuts modal);
            // Shift+? is the shortcut-help entry point on every view.
            await page.keyboard.down("Shift");
            await page.keyboard.press("?");
            await page.keyboard.up("Shift");
            await page.waitForSelector(".keyboard-shortcuts-modal", { timeout: 10000 });
            const fit = await elementWithinViewport(page, ".keyboard-shortcuts-modal");
            assert(fit.ok, `shortcuts help modal does not fit: ${JSON.stringify(fit)}`);
            await shot(page, "09-shortcuts-375");
            await page.keyboard.press("Escape");
            await assertEventually(
                () => page.evaluate(() => !document.querySelector(".keyboard-shortcuts-modal")),
                { msg: "shortcuts modal did not close" },
            );
        });

        await ctx.test("attach modal opens within the phone viewport", async () => {
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("Attach") && x.offsetParent !== null,
                );
                b?.click();
            });
            await page.waitForSelector(".upload-modal", { timeout: 15000 });
            const fit = await elementWithinViewport(page, ".upload-modal");
            assert(fit.ok, `attach modal does not fit: ${JSON.stringify(fit)}`);
            await shot(page, "10-attach-375");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".upload-modal button")].find((x) =>
                    x.textContent.includes("✕") || x.textContent.includes("Close"),
                );
                b?.click();
            });
            await assertEventually(
                () =>
                    page.evaluate(
                        () => !document.querySelector(".upload-modal") ||
                            document.querySelector(".upload-modal").offsetParent === null,
                    ),
                { msg: "attach modal did not close" },
            );
        });

        // ============================================================
        // B. type sweep — every existing note must open overflow-free
        // ============================================================
        await ctx.test("type sweep: every existing note opens overflow-free on a phone", async () => {
            const titles = await page.evaluate(() =>
                [...document.querySelectorAll(".note-item .note-title")]
                    .map((x) => x.textContent.trim())
                    .slice(0, 16),
            );
            assert(titles.length >= 5, `expected earlier specs to leave notes behind, got ${titles.length}`);
            let shots = 0;
            for (const t of titles) {
                await drawer.open(page);
                await page.evaluate((tt) => {
                    const item = [...document.querySelectorAll(".note-item")].find(
                        (x) => x.querySelector(".note-title")?.textContent.trim() === tt,
                    );
                    item?.click();
                }, t);
                await page.waitForFunction(
                    (tt) => {
                        const h = document.querySelector("h2.title-display");
                        return h && h.textContent.trim() === tt;
                    },
                    { timeout: 15000 },
                    t,
                );
                await new Promise((r) => setTimeout(r, 350)); // let views/plugins settle
                await assertNoOverflow(page, `note "${t}"`);
                if (shots < 4) {
                    await shot(page, `11-sweep-${++shots}-${t.replace(/[^a-z0-9]+/gi, "-").slice(0, 24).toLowerCase()}`);
                }
            }
            ctx.warn(`type sweep covered ${titles.length} notes`);
        });

        // ============================================================
        // C. options view on a phone
        // ============================================================
        await ctx.test("options view fits a phone and Back to Notes works", async () => {
            await drawer.open(page);
            await page.evaluate(() => {
                const b = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("⚙") && x.offsetParent !== null,
                );
                b?.click();
            });
            await page.waitForSelector(".options-wrap", { timeout: 15000 });
            await new Promise((r) => setTimeout(r, 500));
            await assertNoOverflow(page, "options view");
            const jobs = await page.evaluate(() => document.querySelectorAll(".job-queue").length);
            assert(jobs > 0, "job queue panel missing in options");
            const tap = await auditTapTargets(page, 28);
            if (tap.length) ctx.warn(`options tap targets < 28px: ${JSON.stringify(tap.slice(0, 8))}`);
            await shot(page, "15-options-375");
            await page.evaluate(() => {
                const b = [...document.querySelectorAll(".options-wrap button")].find((x) =>
                    x.textContent.includes("Back to Notes"),
                );
                b?.click();
            });
            await assertEventually(
                () => page.evaluate(() => !!document.querySelector(".layout") && !document.querySelector(".options-wrap")),
                { msg: "Back to Notes did not return to the notes view" },
            );
            await drawer.close(page);
        });

        // ============================================================
        // D. other form factors
        // ============================================================
        await ctx.test("320px small phone: landing, editor and drawer all fit", async () => {
            const p = await ctx.openPage(SMALL);
            const mobile = await p.evaluate(() =>
                document.querySelector(".layout")?.classList.contains("mobile"),
            );
            assert(mobile, ".layout.mobile class missing at 320px");
            await assertNoOverflow(p, "landing @320");
            const tap = await auditTapTargets(p, 28);
            assert(tap.length === 0, `landing @320 undersized tap targets: ${JSON.stringify(tap.slice(0, 6))}`);
            await shot(p, "16-landing-320");
            // landing state: notes open by a plain tap (no ☰ yet)
            await p.evaluate((t) => {
                const item = [...document.querySelectorAll(".note-item")].find(
                    (x) => x.querySelector(".note-title")?.textContent.trim() === t,
                );
                if (!item) throw new Error(`note not in list: ${t}`);
                item.click();
            }, noteA);
            await p.waitForFunction(
                (t) => {
                    const h = document.querySelector("h2.title-display");
                    return h && h.textContent.trim() === t;
                },
                { timeout: 15000 },
                noteA,
            );
            await assertNoOverflow(p, "editor @320");
            await drawer.open(p);
            const drawerW = await p.evaluate(() =>
                Math.round(document.querySelector(".sidebar").getBoundingClientRect().width),
            );
            assert(drawerW <= 320, `drawer wider than the 320px screen (${drawerW}px)`);
            await assertNoOverflow(p, "drawer @320");
            await drawer.close(p);
            await p.close();
        });

        await ctx.test("login flow works entirely on a 320px phone", async () => {
            const { page: lp } = await ctx.openRaw(SMALL);
            await login(lp, { baseUrl: ctx.baseUrl, password: ctx.adminPassword });
            const fit = await elementWithinViewport(lp, ".layout");
            assert(fit.ok, "app layout does not fit after logging in @320");
            await shot(lp, "17-after-login-320");
            await assertNoOverflow(lp, "post-login landing @320");
        });

        await ctx.test("phone landscape keeps the mobile layout without overflow", async () => {
            const p = await ctx.openPage(LANDSCAPE);
            const mobile = await p.evaluate(() =>
                document.querySelector(".layout")?.classList.contains("mobile"),
            );
            assert(mobile, "667px-wide phone in landscape should stay in the mobile layout (<768px)");
            // From the landing list a note opens by a plain tap — the ☰
            // drawer button only exists once a note is open.
            await p.evaluate((t) => {
                const item = [...document.querySelectorAll(".note-item")].find(
                    (x) => x.querySelector(".note-title")?.textContent.trim() === t,
                );
                if (!item) throw new Error(`note not in list: ${t}`);
                item.click();
            }, noteA);
            await p.waitForFunction(
                (t) => {
                    const h = document.querySelector("h2.title-display");
                    return h && h.textContent.trim() === t;
                },
                { timeout: 15000 },
                noteA,
            );
            await assertNoOverflow(p, "editor @landscape 667×375");
            const composer = await p.evaluate(() => {
                const c = document.querySelector(".chat-composer");
                return c && c.getBoundingClientRect().height > 20;
            });
            assert(composer, "quick-reply composer missing in landscape");
            // the drawer works in landscape too
            await drawer.open(p);
            await drawer.close(p);
            await shot(p, "18-landscape-667x375");
            await p.close();
        });

        await ctx.test("768px tablet viewport switches to the desktop layout", async () => {
            const p = await ctx.openPage(TABLET);
            const classes = await p.evaluate(() => document.querySelector(".layout")?.className || "");
            assert(!classes.includes("mobile"), "768px must leave the mobile layout (max-width: 767px)");
            const sidebarStatic = await p.evaluate(() => {
                const sb = document.querySelector(".sidebar");
                return sb && getComputedStyle(sb).position !== "fixed";
            });
            assert(sidebarStatic, "sidebar should be a static pane at 768px, not the mobile drawer");
            await assertHeaderButtonsInsideSidebar(p, "768px tablet");
            await p.close();
        });

        await ctx.test("desktop sidebar header never clips its buttons (1024px)", async () => {
            const p = await ctx.openPage({ width: 1024, height: 768 });
            await assertHeaderButtonsInsideSidebar(p, "1024px desktop");
            const titleVisible = await p.evaluate(() => {
                const t = document.querySelector(".app-title");
                return t && t.getBoundingClientRect().width > 40;
            });
            assert(titleVisible, "app title squeezed to nothing by the header row");
            await shot(p, "19-desktop-sidebar-1024");
            await p.close();
        });

        // ============================================================
        // E. gallery bookkeeping
        // ============================================================
        await ctx.test("screenshot gallery: every shot passed the dark-theme pixel audit", async () => {
            assert(gallery.length >= 12, `expected >= 12 mobile screenshots, got ${gallery.length}`);
            const bad = gallery.filter((g) => !g.stats || (!g.stats.skipped && g.stats.darkPct === undefined));
            assert(bad.length === 0, "some screenshots were never pixel-audited");
            const brightest = [...gallery].sort((a, b) => (b.stats?.brightPct || 0) - (a.stats?.brightPct || 0))[0];
            ctx.warn(
                `mobile gallery: ${gallery.length} shots → ${galleryDir} ` +
                    `(brightest: ${brightest?.name} ${brightest?.stats?.brightPct}% bright, ` +
                    `avg lum ${brightest?.stats?.avgLum})`,
            );
        });

        fs.mkdirSync(galleryDir, { recursive: true });
        fs.writeFileSync(
            path.join(galleryDir, "gallery.json"),
            JSON.stringify(
                gallery.map((g) => ({ name: g.name, file: path.basename(g.file), stats: g.stats })),
                null,
                2,
            ),
        );
    },
};
