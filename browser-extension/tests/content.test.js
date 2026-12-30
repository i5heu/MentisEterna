"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const content = require("../src/content.js");

function textNode(value) {
    return { nodeType: 3, nodeValue: value };
}

function element(tag, children = [], options = {}) {
    return {
        nodeType: 1,
        nodeName: tag.toUpperCase(),
        tagName: tag.toUpperCase(),
        childNodes: children,
        hidden: Boolean(options.hidden),
        getAttribute: (name) => options.attributes && options.attributes[name] || null,
        querySelectorAll: (selector) => selector === "a" ? options.links || [] : [],
    };
}

function selectionEnv(selection, doc = {}) {
    return {
        document: {
            title: " Example   Page ",
            activeElement: null,
            ...doc,
        },
        window: {
            getSelection: () => ({ toString: () => selection }),
        },
        location: {
            href: "https://example.com/post",
            hostname: "example.com",
        },
    };
}

test("auto capture prefers a non-empty selection without reading the page", () => {
    const env = selectionEnv(" chosen text ", {
        querySelector: () => {
            throw new Error("page extraction must not run for a selection");
        },
    });
    assert.deepEqual(content.capture("auto", env), {
        title: "Example Page",
        url: "https://example.com/post",
        content: "chosen text",
    });
});

test("selection mode fails honestly when the selection is empty", () => {
    const env = selectionEnv("  \n ");
    assert.throws(() => content.capture("selection", env), /Select text/);
});

test("page mode ignores selection and extracts semantic article text", () => {
    const readable = "Readable article content. ".repeat(20);
    const article = element("article", [
        element("script", [textNode("script must not be captured")]),
        element("p", [textNode(readable)]),
        element("p", [textNode("hidden must not be captured")], { hidden: true }),
        element("p", [textNode("aria hidden must not be captured")], {
            attributes: { "aria-hidden": "true" },
        }),
    ]);
    const env = selectionEnv("ignore this selection", {
        querySelector: (selector) => selector === "article" ? article : null,
        querySelectorAll: () => {
            throw new Error("semantic article should avoid readability scoring");
        },
    });
    const clip = content.capture("page", env);
    assert.ok(clip.content.includes("Readable article content."));
    assert.ok(!clip.content.includes("script must not"));
    assert.ok(!clip.content.includes("hidden must not"));
    assert.ok(!clip.content.includes("aria hidden must not"));
    assert.ok(!clip.content.includes("ignore this selection"));
});

test("auto capture falls back to the readable page when selection is blank", () => {
    const readable = "Fallback page text. ".repeat(30);
    const main = element("main", [element("p", [textNode(readable)])]);
    const env = selectionEnv(" ", {
        querySelector: (selector) => selector === "main" ? main : null,
    });
    assert.ok(content.capture("auto", env).content.includes("Fallback page text."));
});

test("readability scoring rejects a link-heavy sidebar in favor of article text", () => {
    const sidebarLink = element("a", [textNode("x".repeat(600))]);
    const sidebar = element("div", [sidebarLink], { links: [sidebarLink] });
    const articleText = element("div", [element("p", [textNode("y".repeat(400))])]);
    const env = selectionEnv("", {
        querySelector: () => null,
        querySelectorAll: (selector) => selector.includes("div") ? [sidebar, articleText] : [],
    });
    const clip = content.capture("page", env);
    assert.ok(clip.content.includes("yyy"));
    assert.ok(!clip.content.includes("xxx"));
});

test("preformatted text preserves newlines, blank lines, and indentation", () => {
    const preText = "  line1\n  line2\n\nline4  ";
    // Block rendering itself must not trim even the first or last pre line.
    assert.equal(content.readableText(element("pre", [textNode(preText)])), preText);

    const article = element("article", [
        element("p", [textNode("Readable prefix. ".repeat(5))]),
        element("pre", [textNode(preText)]),
        element("p", [textNode("Readable suffix. ".repeat(30))]),
    ]);
    const env = selectionEnv("", {
        body: article,
        documentElement: article,
        querySelector: (selector) => selector === "article" ? article : null,
    });
    const clip = content.capture("page", env);
    assert.ok(clip.content.includes(preText), clip.content);
});

test("readability measurement is linear on deeply nested candidates", () => {
    let childReads = 0;
    function countedElement(tag, children) {
        const node = element(tag, []);
        Object.defineProperty(node, "childNodes", {
            get: () => {
                childReads += 1;
                return children;
            },
        });
        return node;
    }

    let root = countedElement("div", [textNode("z".repeat(300))]);
    const candidates = [root];
    for (let depth = 0; depth < 200; depth += 1) {
        root = countedElement("div", [root]);
        candidates.push(root);
    }
    const env = selectionEnv("", {
        body: root,
        documentElement: root,
        querySelector: () => null,
        querySelectorAll: () => candidates,
    });
    content.findReadableRoot(env.document);
    assert.ok(
        childReads <= candidates.length * 2,
        `childNodes reads ${childReads} for ${candidates.length} candidates indicates subtree rescanning`,
    );
});

test("input and textarea selections are captured through their selection offsets", () => {
    const env = selectionEnv("", {
        activeElement: {
            tagName: "TEXTAREA",
            value: "hello world",
            selectionStart: 6,
            selectionEnd: 11,
        },
    });
    env.window.getSelection = () => {
        throw new Error("window selection must not override the active textarea");
    };
    assert.equal(content.capture("selection", env).content, "world");
});

// Regression (security H-4): selecting text inside a password input and
// capturing must never store the real password characters as note content.
test("password and hidden input values are never captured", () => {
    for (const type of ["password", "hidden"]) {
        const env = selectionEnv("", {
            activeElement: {
                tagName: "INPUT",
                type,
                value: "SuperSecret123",
                selectionStart: 0,
                selectionEnd: 14,
            },
        });
        // Selection mode: no capturable selection → honest error, no leak.
        assert.throws(() => content.capture("selection", env), /Select text on the page first/);
        // Auto mode must not fall back to the field value either.
        const autoEnv = selectionEnv("", {
            activeElement: {
                tagName: "INPUT",
                type,
                value: "SuperSecret123",
                selectionStart: 0,
                selectionEnd: 14,
            },
            body: element("body", [element("p", [textNode("public page text")])]),
            documentElement: element("html", [element("body", [element("p", [textNode("public page text")])])]),
            querySelector: () => null,
            querySelectorAll: () => [],
        });
        const captured = content.capture("auto", autoEnv).content;
        assert.ok(!captured.includes("SuperSecret123"), `${type} field value leaked into capture`);
    }
});

test("capture rejects unknown modes", () => {
    assert.throws(() => content.capture("unknown", selectionEnv("text")), /Unknown capture mode/);
});

test("message registration returns capture responses synchronously", () => {
    let listener;
    const ext = {
        runtime: {
            onMessage: {
                addListener: (callback) => {
                    listener = callback;
                },
            },
        },
    };
    content.register(ext, selectionEnv("message text"));
    let response;
    const result = listener({ type: "mentis:capture", mode: "selection" }, null, (value) => {
        response = value;
    });
    assert.equal(result, false);
    assert.equal(response.ok, true);
    assert.equal(response.clip.content, "message text");

    let ignored = true;
    assert.equal(listener({ type: "other" }, null, () => {
        ignored = false;
    }), false);
    assert.equal(ignored, true);
});
