import { isInsecureFeedURL, itemHref, safeHref } from "../url.js";

// Item URLs come from the subscribed feeds' <link> elements — hostile feed
// publishers (or anyone tampering with a plain-http feed in transit) control
// them. These tests pin the render boundary: only absolute http(s) URLs may
// ever become a href.

describe("rss safeHref", () => {
    it("keeps absolute http(s) URLs", () => {
        expect(safeHref("https://example.com/article?utm=x#frag")).toBe(
            "https://example.com/article?utm=x#frag",
        );
        expect(safeHref("http://example.com/a")).toBe("http://example.com/a");
        expect(safeHref("HTTPS://Example.Com/@a")).toBe("https://example.com/@a");
        expect(safeHref("  https://example.com/x?y=1#z  ")).toBe(
            "https://example.com/x?y=1#z",
        );
    });

    it("drops executable schemes", () => {
        expect(
            safeHref("javascript:fetch('/api/notes',{method:'POST'})"),
        ).toBeNull();
        expect(safeHref(" javascript:alert(1)")).toBeNull();
        expect(safeHref("data:text/html,<script>alert(1)</script>")).toBeNull();
        expect(safeHref("vbscript:msgbox(1)")).toBeNull();
        expect(safeHref("file:///etc/passwd")).toBeNull();
    });

    it("drops non-absolute and unparseable values", () => {
        expect(safeHref("//evil.example/a")).toBeNull();
        expect(safeHref("/article")).toBeNull();
        expect(safeHref("example.com")).toBeNull();
        expect(safeHref("")).toBeNull();
        expect(safeHref("   ")).toBeNull();
    });

    it("drops URLs with embedded control characters", () => {
        expect(safeHref("https://evil.example/\u0000javascript:alert(1)")).toBeNull();
        expect(safeHref("https://evil.example/x\njavascript:alert(1)")).toBeNull();
    });

    it("drops non-strings", () => {
        expect(safeHref(null)).toBeNull();
        expect(safeHref(undefined)).toBeNull();
        expect(safeHref(42)).toBeNull();
        expect(safeHref({ href: "https://x.example" })).toBeNull();
    });
});

describe("rss itemHref", () => {
    it("picks the stored article URL when it is http(s)", () => {
        expect(itemHref({ url: "https://example.com/a" })).toBe(
            "https://example.com/a",
        );
    });

    it("yields null for executable, missing, and malformed URLs", () => {
        expect(itemHref({ url: "javascript:alert(1)" })).toBeNull();
        expect(itemHref({ url: "" })).toBeNull();
        expect(itemHref({})).toBeNull();
        expect(itemHref(null)).toBeNull();
        expect(itemHref(undefined)).toBeNull();
    });
});

describe("rss isInsecureFeedURL", () => {
    it("flags plain-http feed URLs", () => {
        expect(isInsecureFeedURL("http://example.com/feed.xml")).toBe(true);
        expect(isInsecureFeedURL("  HTTP://Example.COM/feed  ")).toBe(true);
    });

    it("passes https and non-URL input", () => {
        expect(isInsecureFeedURL("https://example.com/feed.xml")).toBe(false);
        expect(isInsecureFeedURL("")).toBe(false);
        expect(isInsecureFeedURL(null)).toBe(false);
        expect(isInsecureFeedURL(undefined)).toBe(false);
        expect(isInsecureFeedURL(42)).toBe(false);
    });
});
