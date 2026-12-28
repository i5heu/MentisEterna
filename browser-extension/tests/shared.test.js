"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const shared = require("../src/shared.js");

test("normalizeServerUrl accepts app origins and normalizes trailing slashes", () => {
    assert.equal(shared.normalizeServerUrl(" https://notes.example.com/ "), "https://notes.example.com");
    assert.equal(shared.normalizeServerUrl("http://192.168.1.20:8080"), "http://192.168.1.20:8080");
});

test("normalizeServerUrl rejects non-origin and unsafe values", () => {
    for (const value of [
        "",
        "javascript:alert(1)",
        "https://user:pass@example.com",
        "https://example.com/app",
        "https://example.com/?x=1",
        "https://example.com/#fragment",
        "not a URL",
    ]) {
        assert.throws(() => shared.normalizeServerUrl(value), undefined, value);
    }
});

test("parseSettings normalizes token, parent, tags, and open-note behavior", () => {
    const settings = shared.parseSettings({
        serverUrl: "https://notes.example.com/",
        ingestToken: " secret ",
        parentId: "42",
        tags: "#Reading, research, reading, ,Go",
        openNote: false,
    });
    assert.deepEqual(settings, {
        serverUrl: "https://notes.example.com",
        ingestToken: "secret",
        parentId: 42,
        tags: ["reading", "research", "go"],
        openNote: false,
    });
    assert.equal(shared.parseSettings({
        serverUrl: "https://notes.example.com",
        ingestToken: "secret",
    }).openNote, true);
});

test("parseSettings requires a token and valid parent ID", () => {
    assert.throws(() => shared.parseSettings({ serverUrl: "https://example.com" }), /INGEST_TOKEN/);
    for (const parentId of [0, -2, 1.5, "abc", true]) {
        assert.throws(() => shared.parseParentId(parentId), /positive integer/);
    }
    assert.equal(shared.parseParentId(""), null);
    assert.equal(shared.parseParentId(null), null);
    assert.equal(shared.parseParentId("17"), 17);
});

test("parseTags accepts arrays and comma-separated values with deduplication", () => {
    assert.deepEqual(
        shared.parseTags(["#One, two", " TWO ", "three", ""]),
        ["one", "two", "three"],
    );
});

test("buildWebClipPayload matches the server contract", () => {
    const payload = shared.buildWebClipPayload({
        title: "  Example   Article ",
        url: "HTTPS://example.com/article_(one)?x=1#part",
        content: "First line\r\nSecond line",
    }, { parentId: 42, tags: ["#Reading", "Go"] });
    assert.deepEqual(payload, {
        title: "Example Article",
        url: "https://example.com/article_(one)?x=1#part",
        content: "First line\nSecond line",
        parent_id: 42,
        tags: ["reading", "go"],
    });
});

test("buildWebClipPayload rejects empty content and unsafe source URLs", () => {
    assert.throws(() => shared.buildWebClipPayload({
        url: "https://example.com", content: " \n ",
    }, {}), /no text/);
    for (const url of [
        "javascript:alert(1)",
        "data:text/html,hello",
        "/relative",
        "https://user:pass@example.com/",
        "https://example.com/a b",
        "https://example.com/<script>",
        "https://example.com/%zz",
        "https://example.com/%",
        "https://example.com/#%zz",
    ]) {
        assert.throws(() => shared.buildWebClipPayload({ url, content: "text" }, {}), undefined, url);
    }
});

test("content truncation is Unicode-safe, visible, and idempotent", () => {
    const raw = "🙂".repeat(shared.MAX_CONTENT_LENGTH + 1);
    const once = shared.normalizeContent(raw);
    assert.ok(once.endsWith(shared.TRUNCATED_NOTICE));
    const prefix = once.slice(0, -shared.TRUNCATED_NOTICE.length);
    assert.equal(Array.from(prefix).length, shared.MAX_CONTENT_LENGTH);
    assert.equal(shared.normalizeContent(once), once);
    assert.equal(shared.normalizeContent("a\r\nb\rc"), "a\nb\nc");
});

test("title normalization collapses whitespace and caps by code point", () => {
    assert.equal(shared.normalizeTitle("  A\n title\t here "), "A title here");
    assert.equal(shared.normalizeTitle(" "), "Web clip");
    const capped = shared.normalizeTitle("🙂".repeat(shared.MAX_TITLE_LENGTH + 1));
    assert.equal(Array.from(capped).length, shared.MAX_TITLE_LENGTH);
    assert.ok(capped.endsWith("…"));
    assert.equal(shared.normalizeTitle(capped), capped);
});

test("Go whitespace and tag normalization match server edge cases", () => {
    assert.equal(shared.normalizeContent("\u0085hello\u0085"), "hello");
    assert.equal(shared.normalizeTitle("\u0085Hello\u0085   world\u0085"), "Hello world");
    assert.equal(shared.normalizeContent("\uFEFFhello\uFEFF"), "\uFEFFhello\uFEFF");
    assert.deepEqual(shared.parseTags([" #C", "# # D"]), ["c", "d"]);
});

test("normalizeSourceUrl enforces length and http(s) provenance", () => {
    assert.equal(
        shared.normalizeSourceUrl("  https://example.com/a_(b)?x=1#f  "),
        "https://example.com/a_(b)?x=1#f",
    );
    assert.equal(
        shared.normalizeSourceUrl("https://example.com/a%20b"),
        "https://example.com/a%20b",
    );
    assert.equal(
        shared.normalizeSourceUrl("https://example.com/search?q=100%"),
        "https://example.com/search?q=100%",
    );
    assert.throws(
        () => shared.normalizeSourceUrl(`https://example.com/${"a".repeat(shared.MAX_URL_LENGTH)}`),
        /exceeds/,
    );
});
