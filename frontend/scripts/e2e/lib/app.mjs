// High-level app-driving helpers for E2E specs: login through the real UI,
// page management, note creation through Monaco, button/text helpers.
//
// Selectors pinned by the selector inventories (AGENTS.md "Browser E2E").

import { assertEventually } from "./report.mjs";

// Log in through the real LoginView (password form inside the collapsed
// <details>, then skip the passkey prompt). Only needed for a FRESH browser
// context — pages in an already-logged-in context just need openApp().
export async function login(page, { baseUrl, username = "admin", password }) {
    await page.goto(baseUrl, { waitUntil: "networkidle2" });
    await page.waitForSelector("form input", { timeout: 15000 });
    await page.click("summary.password-toggle");
    await page.waitForFunction(
        () => {
            const inp = document.querySelector("form input");
            return inp && inp.offsetParent !== null;
        },
        { timeout: 5000 },
    );
    const inputs = await page.$$("form input");
    if (inputs.length < 2) throw new Error("login form did not render two inputs");
    await inputs[0].type(username);
    await inputs[1].type(password);
    await page.click("form button[type=submit]");
    // Password login lands on the "register a passkey" prompt; skip it.
    await page.waitForSelector(".skip-btn", { timeout: 15000 });
    await page.click(".skip-btn");
    await page.waitForSelector(".layout", { timeout: 15000 });
}

// Navigate an already-authenticated page (session cookie in the context)
// to the app root and wait for the main layout.
export async function openApp(page, baseUrl) {
    await page.goto(baseUrl, { waitUntil: "networkidle2" });
    await page.waitForSelector(".layout", { timeout: 15000 });
}

// Wait for a visible button whose trimmed text matches `re` (string = exact
// label, RegExp = tested against the trimmed text) and click it.
export async function clickButtonByText(page, re, { timeout = 15000, scope = "" } = {}) {
    const rx = re instanceof RegExp ? re : new RegExp(`^\\s*${escapeRe(re)}\\s*$`);
    await page.waitForFunction(
        (sel, rxs) => {
            const rx2 = new RegExp(rxs);
            return [...document.querySelectorAll(sel + " button")].some(
                (b) => rx2.test(b.textContent.trim()) && !b.disabled && b.offsetParent !== null,
            );
        },
        { timeout },
        scope, rx.source,
    );
    return page.evaluate(
        (sel, rxs) => {
            const rx2 = new RegExp(rxs);
            const b = [...document.querySelectorAll(sel + " button")].find(
                (x) => rx2.test(x.textContent.trim()) && !x.disabled,
            );
            if (!b) return null;
            b.click();
            return b.textContent.trim();
        },
        scope, rx.source,
    );
}

// Click a button identified by a glyph fragment of its text (📌 🔒 ⚡ ⚙ ✕ …),
// optionally scoped to a container selector.
export async function clickGlyphButton(page, glyph, { scope = "", timeout = 10000 } = {}) {
    await page.waitForFunction(
        (sel, g) =>
            [...document.querySelectorAll(sel + " button")].some(
                (b) => b.textContent.includes(g) && !b.disabled && b.offsetParent !== null,
            ),
        { timeout },
        scope, glyph,
    );
    return page.evaluate(
        (sel, g) => {
            const b = [...document.querySelectorAll(sel + " button")].find(
                (x) => x.textContent.includes(g) && !x.disabled,
            );
            if (!b) return false;
            b.click();
            return true;
        },
        scope, glyph,
    );
}

// Wait until some element matching `sel` contains `text`.
export function waitForTextIn(page, sel, text, { timeout = 15000 } = {}) {
    return page.waitForFunction(
        (s, t) => {
            const els = [...document.querySelectorAll(s)];
            return els.some((el) => el.textContent && el.textContent.includes(t));
        },
        { timeout },
        sel, text,
    );
}

export function countSel(page, sel) {
    return page.evaluate((s) => document.querySelectorAll(s).length, sel);
}

export function pageText(page) {
    return page.evaluate(() => document.body.innerText);
}

// ---- note lifecycle -----------------------------------------------------------

// Switch the open note into edit mode (✎ Edit button).
export async function startEdit(page, { timeout = 15000 } = {}) {
    await clickButtonByText(page, "✎ Edit", { timeout });
    await page.waitForSelector("input.title-input", { timeout });
}

// Click Save and wait for view mode (title display) to return.
export async function saveNote(page, { timeout = 20000 } = {}) {
    await clickButtonByText(page, "Save", { timeout });
    await page.waitForSelector("h2.title-display", { timeout });
    await new Promise((r) => setTimeout(r, 300)); // let list refresh settle
}

// Wait until the sidebar list contains a note with exactly this title.
export function waitForNoteInList(page, title, { timeout = 20000 } = {}) {
    return page.waitForFunction(
        (t) =>
            [...document.querySelectorAll(".note-item .note-title")].some(
                (x) => x.textContent.trim() === t,
            ),
        { timeout },
        title,
    );
}

// Pick a note type through the searchable combobox (NoteTypePicker.vue):
// focus the input, open the dropdown with ArrowDown (works even when the
// input already has focus), and click the option carrying the type id.
// Waits for Monaco's lazy mount + settle first: a fresh draft's Monaco
// STEALS FOCUS on mount, and the steal would blur the picker input
// mid-pick (closing the dropdown). Instant when Monaco is already mounted.
export async function selectNoteType(page, type, { timeout = 15000 } = {}) {
    await page
        .waitForSelector(".body-monaco .monaco-editor", { timeout })
        .catch(() => {});
    await new Promise((r) => setTimeout(r, 400));
    await page.waitForSelector(".note-type-picker .note-type-input", { timeout });
    await page.evaluate(() =>
        document.querySelector(".note-type-picker .note-type-input").focus(),
    );
    await page.keyboard.press("ArrowDown");
    await page.waitForSelector(".note-type-picker .note-type-dropdown", {
        timeout: 5000,
    });
    await page.evaluate((t) => {
        const opt = [
            ...document.querySelectorAll(".note-type-picker .note-type-option"),
        ].find((x) => x.dataset.value === t);
        if (!opt) throw new Error(`note type option not found: ${t}`);
        opt.click();
    }, type);
    await page.waitForFunction(
        (t) =>
            document.querySelector(".note-type-picker .note-type-input")
                ?.dataset.value === t &&
            !document.querySelector(".note-type-picker .note-type-dropdown"),
        { timeout: 5000 },
        type,
    );
}

// Create a note through the UI (New → optional type → title → Monaco body →
// Save) and wait for it to land in the sidebar. Returns the note id parsed
// from the URL. Explicit titles are always set: blank titles would be
// auto-generated by the LLM (mock or not), which would break list lookups.
export async function createNote(page, { title, body = "", type = "", timeout = 30000 } = {}) {
    await page.click(".new-btn");
    await page.waitForSelector(".editor-pane", { timeout });
    await page.waitForSelector(".body-monaco", { timeout }); // Monaco is lazy-mounted
    // Monaco STEALS FOCUS when it finishes mounting (autoFocus): typing the
    // title during the mount window loses every keystroke after the first
    // (notes saved with one-char titles). Wait for the mounted editor and
    // settle before touching the title input.
    await page.waitForSelector(".body-monaco .monaco-editor", { timeout });
    await new Promise((r) => setTimeout(r, 400));
    if (type) {
        await selectNoteType(page, type, { timeout });
    }
    if (title) {
        await page.click("input.title-input");
        await page.type("input.title-input", title, { delay: 20 });
    }
    if (body) {
        await typeBody(page, body, { timeout });
    }
    await saveNote(page, { timeout });
    await waitForNoteInList(page, title, { timeout });
    return noteIdFromUrl(page.url());
}

// Wait for the asynchronous vss_index job for one note. Embedding-backed
// tests must not mistake an unindexed note for a retrieval or privacy bug.
export async function waitForNoteIndexed(page, noteID, { timeout = 30000 } = {}) {
    if (!Number.isInteger(noteID) || noteID <= 0) {
        throw new Error(`invalid note id for index wait: ${noteID}`);
    }
    const outcome = await assertEventually(
        () =>
            page.evaluate(async (id) => {
                const resp = await fetch("/jobs", { credentials: "include" });
                if (!resp.ok) return null;
                const data = await resp.json();
                const run = (data.runs || []).find(
                    (r) => r.job_name === "vss_index" && r.payload?.note_id === id,
                );
                if (!run) return null;
                if (run.status === "done" || run.status === "completed") return { status: "done" };
                if (["errored", "failed", "cancelled"].includes(run.status)) {
                    return { status: "errored", error: run.error || "unknown job error" };
                }
                return null;
            }, noteID),
        { timeout, msg: `note ${noteID} indexing did not complete` },
    );
    if (outcome.status !== "done") {
        throw new Error(`note ${noteID} indexing failed: ${outcome.error}`);
    }
}

// Type text into the Monaco body editor with a readiness check: the editor
// instance (`.monaco-editor`) must exist and the typed text must show up in
// `.view-lines` — a click on the container before Monaco finished mounting
// silently drops keystrokes, and `.view-lines` renders asynchronously, so
// poll for the text and retry the whole type once if it never lands.
export async function typeBody(page, text, { timeout = 20000, clearFirst = false } = {}) {
    await page.waitForSelector(".body-monaco .monaco-editor", { timeout });
    // Multi-line text: .view-lines renders each line as its own block
    // (textContent has NO separator between lines), so only the FIRST line
    // is a reliable substring — and its spaces render as U+00A0, which
    // monacoText normalizes.
    const snippet = (text.split("\n")[0] || text).slice(0, 40).replace(/\s+/g, " ").trim();
    // puppeteer's type() does not map "\n" to the Enter key — type
    // line-by-line and press Enter between lines.
    const lines = text.split("\n");
    for (let attempt = 0; attempt < 2; attempt++) {
        await page.click(".body-monaco .monaco-editor");
        // Two snap-Chromium quirks: Monaco focuses its edit context
        // asynchronously after the mousedown (typing immediately can land
        // in the previously focused element), and fast key events (<10 ms
        // apart) get dropped by the headless input pipeline. Settle, then
        // type slowly.
        await new Promise((r) => setTimeout(r, 400));
        if (clearFirst || attempt > 0) {
            await page.keyboard.down("Control");
            await page.keyboard.press("KeyA");
            await page.keyboard.up("Control");
        }
        for (let i = 0; i < lines.length; i++) {
            if (i > 0) await page.keyboard.press("Enter");
            if (lines[i]) await page.keyboard.type(lines[i], { delay: 20 });
        }
        for (let i = 0; i < 25; i++) {
            if ((await monacoText(page)).includes(snippet)) return;
            await new Promise((r) => setTimeout(r, 100));
        }
    }
    throw new Error(`Monaco body typing did not register: "${snippet}"`);
}

// Open a note by clicking its sidebar item; waits for the title display.
export async function selectNoteByTitle(page, title, { timeout = 20000 } = {}) {
    await waitForNoteInList(page, title, { timeout });
    await page.evaluate((t) => {
        const item = [...document.querySelectorAll(".note-item")].find(
            (x) => x.querySelector(".note-title")?.textContent.trim() === t,
        );
        if (!item) throw new Error(`note item not found: ${t}`);
        item.click();
    }, title);
    await page.waitForFunction(
        (t) => {
            const h = document.querySelector("h2.title-display");
            return h && h.textContent.trim() === t;
        },
        { timeout },
        title,
    );
}

export function noteIdFromUrl(url) {
    const m = url.match(/\/note\/(\d+)/);
    return m ? Number(m[1]) : null;
}

// Type into the Monaco body editor, REPLACING existing content.
export async function setMonacoBody(page, text, { timeout = 20000 } = {}) {
    await typeBody(page, text, { timeout, clearFirst: true });
}

// The visible text of the Monaco body (rendered line contents). Monaco's
// view-lines render plain spaces as non-breaking spaces (U+00A0), so
// collapse all whitespace — otherwise `.includes("some text")` checks
// against typed text silently fail.
export function monacoText(page) {
    return page.evaluate(() => {
        const lines = document.querySelector(".body-monaco .view-lines");
        return lines ? lines.textContent.replace(/\s+/g, " ") : "";
    });
}

function escapeRe(s) {
    return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}
