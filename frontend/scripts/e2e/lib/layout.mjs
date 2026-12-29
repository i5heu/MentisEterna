// In-page layout audits for the mobile specs: horizontal overflow, tap-target
// sizes, modal fit — plus the screenshot capture that feeds pixels.mjs.

import fs from "node:fs";
import path from "node:path";
import { decodePng, assertDarkTheme } from "./pixels.mjs";

// Horizontal overflow: the document must not scroll sideways, and no visible
// element may stick out past the right viewport edge (unless an ancestor
// scrolls horizontally — code blocks etc. are allowed to scroll inside).
export async function auditHorizontalOverflow(page) {
    return page.evaluate(() => {
        const visible = (el) => {
            if (el.checkVisibility) return el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
            return el.offsetParent !== null || getComputedStyle(el).position === "fixed";
        };
        const horizScrollAncestor = (el) => {
            let n = el.parentElement;
            while (n && n !== document.documentElement) {
                const st = getComputedStyle(n);
                if (/(auto|scroll)/.test(st.overflowX) && n.scrollWidth > n.clientWidth + 2) return true;
                n = n.parentElement;
            }
            return false;
        };
        const describe = (el) => {
            const cls =
                typeof el.className === "string" && el.className
                    ? "." + el.className.trim().split(/\s+/).slice(0, 3).join(".")
                    : "";
            const id = el.id ? "#" + el.id : "";
            return el.tagName.toLowerCase() + id + cls;
        };
        const innerW = window.innerWidth;
        const doc = document.documentElement;
        const docOverflow = doc.scrollWidth > innerW + 1;
        const offenders = [];
        for (const el of document.querySelectorAll("*")) {
            if (!visible(el)) continue;
            // Monaco's internal virtualization layers report widths up to
            // 16777215px (CSS int max) while being clipped inside the
            // editor's own scrollable — never real viewport overflow.
            if (el.closest(".monaco-editor")) continue;
            const r = el.getBoundingClientRect();
            if (r.width < 1 || r.height < 1) continue;
            if (r.right > innerW + 1 && !horizScrollAncestor(el)) {
                offenders.push({ sel: describe(el), right: Math.round(r.right), w: Math.round(r.width) });
            }
        }
        offenders.sort((a, b) => b.right - a.right);
        return { innerW, docScrollW: doc.scrollWidth, docOverflow, offenders: offenders.slice(0, 20) };
    });
}

// Tap targets: visible interactive elements must meet the requested mobile
// floor. Dense .btn-sm rows are the documented exception.
export async function auditTapTargets(page, minH = 30) {
    return page.evaluate(
        (minHeight) => {
            const visible = (el) => {
                if (el.checkVisibility) return el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
                return el.offsetParent !== null || getComputedStyle(el).position === "fixed";
            };
            const describe = (el) => {
                const cls =
                    typeof el.className === "string" && el.className
                        ? "." + el.className.trim().split(/\s+/).slice(0, 3).join(".")
                        : "";
                return el.tagName.toLowerCase() + (el.id ? "#" + el.id : "") + cls;
            };
            const out = [];
            const sel =
                "button, a[href], input:not([type=hidden]), select, textarea, summary, [role=button], .note-item";
            for (const el of document.querySelectorAll(sel)) {
                if (!visible(el)) continue;
                // Dense .btn-sm rows are the documented mobile exception.
                if (el.classList.contains("btn-sm")) continue;
                const r = el.getBoundingClientRect();
                if (r.height < 1 || r.width < 1) continue;
                if (r.height < minHeight) {
                    out.push({
                        sel: describe(el),
                        text: (el.textContent || el.value || el.getAttribute("aria-label") || "")
                            .trim()
                            .slice(0, 24),
                        w: Math.round(r.width),
                        h: Math.round(r.height),
                    });
                }
            }
            return out;
        },
        minH,
    );
}

// A single element (modal, popup) sits fully inside the viewport.
export async function elementWithinViewport(page, sel) {
    return page.evaluate((s) => {
        const el = document.querySelector(s);
        const visible = (e) => {
            if (e.checkVisibility) return e.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
            return e.offsetParent !== null || getComputedStyle(e).position === "fixed";
        };
        if (!el || !visible(el)) return { ok: false, reason: "missing/invisible" };
        const r = el.getBoundingClientRect();
        const ok =
            r.left >= -1 && r.right <= window.innerWidth + 1 && r.top >= -1 && r.bottom <= window.innerHeight + 1;
        return {
            ok,
            rect: { l: Math.round(r.left), t: Math.round(r.top), r: Math.round(r.right), b: Math.round(r.bottom) },
            vw: window.innerWidth,
            vh: window.innerHeight,
        };
    }, sel);
}

// Capture a viewport screenshot, run the dark-theme pixel audit on it, and
// save it into the report's mobile gallery (failures keep the image for the
// human to inspect).
export async function shotMobile(page, dir, name, { expectDark = true, maxMidPct = 30 } = {}) {
    fs.mkdirSync(dir, { recursive: true });
    const file = path.join(dir, `${name}.png`);
    const buf = await page.screenshot({ path: file, type: "png" });
    const stats = expectDark
        ? assertDarkTheme(decodePng(buf), { label: name, maxMidPct })
        : { skipped: "dark-theme audit disabled for this shot" };
    return { file, stats };
}
