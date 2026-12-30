(function (root, factory) {
    if (typeof module === "object" && module.exports) {
        module.exports = factory(require("./shared.js"));
    } else if (!root.MentisClipperContent) {
        const api = factory(root.MentisClipper);
        root.MentisClipperContent = api;
        const ext = root.browser ?? root.chrome;
        if (ext && ext.runtime && ext.runtime.onMessage) {
            api.register(ext, {
                document: root.document,
                window: root,
                location: root.location,
            });
        }
    }
})(globalThis, function (shared) {
    "use strict";

    const MESSAGE_TYPE = "mentis:capture";
    const MIN_READABLE_LENGTH = 250;
    const BLOCK_SEPARATOR = "\uE000";
    const TEXT_ESCAPE = "\uE001";
    const PRE_BLOCK_SEPARATOR = "\uE002";
    const ESCAPED_TEXT = new RegExp(`${TEXT_ESCAPE}([esp])`, "g");
    const SKIP_TAGS = new Set([
        "script", "style", "noscript", "template", "iframe", "svg", "form",
        "button", "select", "nav", "aside", "header", "footer",
    ]);
    const BLOCK_TAGS = new Set([
        "p", "div", "br", "li", "ul", "ol", "h1", "h2", "h3", "h4",
        "h5", "h6", "blockquote", "pre", "table", "tr", "section",
        "article", "hr", "dl", "dd", "dt", "main", "body",
    ]);

    function protectText(value) {
        return String(value)
            .replaceAll(TEXT_ESCAPE, `${TEXT_ESCAPE}e`)
            .replaceAll(BLOCK_SEPARATOR, `${TEXT_ESCAPE}s`)
            .replaceAll(PRE_BLOCK_SEPARATOR, `${TEXT_ESCAPE}p`);
    }

    function restoreText(value) {
        return String(value).replace(ESCAPED_TEXT, (_match, code) => {
            if (code === "e") return TEXT_ESCAPE;
            return code === "s" ? BLOCK_SEPARATOR : PRE_BLOCK_SEPARATOR;
        });
    }

    function nodeText(node, insidePre = false) {
        if (!node) return "";
        if (node.nodeType === 3) {
            const value = protectText(node.nodeValue || "");
            return insidePre ? value : value.replace(/\s+/g, " ");
        }
        if (node.nodeType !== 1 && node.nodeType !== 9 && node.nodeType !== 11) return "";
        const tag = String(node.nodeName || "").toLowerCase();
        if (SKIP_TAGS.has(tag)) return "";
        if (node.nodeType === 1) {
            if (node.hidden) return "";
            if (typeof node.getAttribute === "function" && node.getAttribute("aria-hidden") === "true") {
                return "";
            }
        }
        const pre = insidePre || tag === "pre" || tag === "textarea";
        let text = "";
        for (const child of Array.from(node.childNodes || [])) {
            text += nodeText(child, pre);
        }
        if (!BLOCK_TAGS.has(tag)) return text;
        const separator = pre ? PRE_BLOCK_SEPARATOR : BLOCK_SEPARATOR;
        return `${separator}${text}${separator}`;
    }

    function collapseTextLines(raw) {
        const tokens = String(raw ?? "")
            .replace(/\r\n?/g, "\n")
            .split(new RegExp(`(${BLOCK_SEPARATOR}|${PRE_BLOCK_SEPARATOR})`, "g"));
        const blocks = [];
        let pre = false;
        for (const token of tokens) {
            if (token === BLOCK_SEPARATOR) {
                pre = false;
                continue;
            }
            if (token === PRE_BLOCK_SEPARATOR) {
                pre = true;
                continue;
            }
            if (!token) continue;
            blocks.push(pre ? token : token.trim());
        }
        return restoreText(blocks.filter(Boolean).join("\n\n"));
    }

    function readableText(node) {
        return collapseTextLines(nodeText(node));
    }

    // Measure every element once in post-order. Scoring candidates from this
    // map avoids the former candidates × subtree (quadratic) traversal on
    // deeply nested pages. Lengths are heuristic metrics, not rendered text.
    function measureTree(root) {
        const metrics = new Map();
        function visit(node, insideLink, insidePre) {
            if (!node) return { text: 0, link: 0 };
            if (node.nodeType === 3) {
                const raw = String(node.nodeValue || "");
                const normalized = insidePre ? raw : raw.replace(/\s+/g, " ");
                const length = normalized.trim() ? Array.from(normalized).length : 0;
                return { text: length, link: insideLink ? length : 0 };
            }
            if (node.nodeType !== 1 && node.nodeType !== 9 && node.nodeType !== 11) {
                return { text: 0, link: 0 };
            }
            const tag = String(node.nodeName || "").toLowerCase();
            const hidden = node.nodeType === 1 && (node.hidden ||
                (typeof node.getAttribute === "function" && node.getAttribute("aria-hidden") === "true"));
            if (SKIP_TAGS.has(tag) || hidden) {
                const empty = { text: 0, link: 0 };
                if (node.nodeType === 1) metrics.set(node, empty);
                return empty;
            }
            const linked = insideLink || tag === "a";
            const pre = insidePre || tag === "pre" || tag === "textarea";
            let text = 0;
            let link = 0;
            for (const child of Array.from(node.childNodes || [])) {
                const childMetric = visit(child, linked, pre);
                text += childMetric.text;
                link += childMetric.link;
            }
            const metric = { text, link };
            if (node.nodeType === 1) metrics.set(node, metric);
            return metric;
        }
        visit(root, false, false);
        return metrics;
    }

    function metricFor(node, metrics) {
        if (metrics.has(node)) return metrics.get(node);
        const measured = measureTree(node);
        return measured.get(node) || { text: 0, link: 0 };
    }

    function findReadableRoot(doc) {
        const traversalRoot = doc.body || doc.documentElement || null;
        const metrics = traversalRoot ? measureTree(traversalRoot) : new Map();
        if (typeof doc.querySelector === "function") {
            for (const selector of ["article", "main", "[role='main']"]) {
                const candidate = doc.querySelector(selector);
                if (candidate && metricFor(candidate, metrics).text >= MIN_READABLE_LENGTH) {
                    return candidate;
                }
            }
        }

        let best = null;
        let bestScore = -1;
        const candidates = typeof doc.querySelectorAll === "function"
            ? Array.from(doc.querySelectorAll("div, section, article, main, td, body"))
            : [];
        for (const candidate of candidates) {
            const metric = metricFor(candidate, metrics);
            const length = metric.text;
            if (length < MIN_READABLE_LENGTH) continue;
            const density = Math.min(1, metric.link / length);
            const score = length * (1 - density) * (1 - density);
            if (score > bestScore) {
                best = candidate;
                bestScore = score;
            }
        }
        return best || doc.body || doc.documentElement || null;
    }

    function extractPage(doc) {
        const root = findReadableRoot(doc);
        const content = shared.normalizeContent(root ? readableText(root) : "");
        if (!content) throw new Error("No readable page text found.");
        return content;
    }

    function selectedText(win, doc) {
        const active = doc.activeElement;
        const tag = String(active && (active.tagName || active.nodeName) || "").toUpperCase();
        if ((tag === "INPUT" || tag === "TEXTAREA") && active &&
            typeof active.selectionStart === "number" && typeof active.selectionEnd === "number" &&
            active.selectionEnd > active.selectionStart) {
            // Never read values out of credential or hidden fields: selecting
            // text inside a password input and capturing would store the real
            // password characters as note content (which then flows into
            // embeddings and LLM auto-tag calls). Fall through to the normal
            // window selection instead.
            const inputType = String(active.type || "").toLowerCase();
            if (tag === "INPUT" && (inputType === "password" || inputType === "hidden")) {
                return "";
            }
            return String(active.value || "").slice(active.selectionStart, active.selectionEnd);
        }
        if (!win || typeof win.getSelection !== "function") return "";
        const selection = win.getSelection();
        return selection ? selection.toString() : "";
    }

    function capture(mode, env) {
        const scope = env || {
            document: globalThis.document,
            window: globalThis,
            location: globalThis.location,
        };
        const doc = scope.document;
        if (!doc) throw new Error("The page document is unavailable.");
        const captureMode = mode || "auto";
        if (!["auto", "selection", "page"].includes(captureMode)) {
            throw new Error(`Unknown capture mode: ${captureMode}`);
        }

        const selection = shared.normalizeContent(selectedText(scope.window, doc));
        let content;
        if ((captureMode === "auto" || captureMode === "selection") && selection) {
            content = selection;
        } else if (captureMode === "selection") {
            throw new Error("Select text on the page first.");
        } else {
            content = extractPage(doc);
        }

        let rawTitle = doc.title || "";
        if (!rawTitle && typeof doc.querySelector === "function") {
            const heading = doc.querySelector("h1");
            rawTitle = heading ? readableText(heading) : "";
        }
        if (!rawTitle && scope.location) rawTitle = scope.location.hostname || "";
        return {
            title: shared.normalizeTitle(rawTitle),
            url: String(scope.location && scope.location.href || ""),
            content,
        };
    }

    function register(ext, env) {
        ext.runtime.onMessage.addListener((message, _sender, sendResponse) => {
            if (!message || message.type !== MESSAGE_TYPE) return false;
            try {
                sendResponse({ ok: true, clip: capture(message.mode, env) });
            } catch (error) {
                sendResponse({
                    ok: false,
                    error: error instanceof Error ? error.message : String(error),
                });
            }
            return false;
        });
    }

    return {
        MESSAGE_TYPE,
        nodeText,
        collapseTextLines,
        readableText,
        measureTree,
        findReadableRoot,
        extractPage,
        selectedText,
        capture,
        register,
    };
});
