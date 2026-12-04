import { notifHref, safeHref } from "../url.js";

describe("mastodon safeHref", () => {
    it("keeps absolute http(s) URLs", () => {
        expect(safeHref("https://mastodon.social/@alice")).toBe(
            "https://mastodon.social/@alice",
        );
        expect(safeHref("http://instance.example/@bob/7")).toBe(
            "http://instance.example/@bob/7",
        );
        expect(safeHref("HTTPS://Instance.Example/@a")).toBe(
            "https://instance.example/@a",
        );
        expect(safeHref("  https://instance.example/x?y=1#z  ")).toBe(
            "https://instance.example/x?y=1#z",
        );
    });

    it("drops executable schemes", () => {
        expect(safeHref("javascript:alert(document.cookie)")).toBeNull();
        expect(safeHref(" javascript:alert(1)")).toBeNull();
        expect(safeHref("data:text/html,<script>alert(1)</script>")).toBeNull();
        expect(safeHref("vbscript:msgbox(1)")).toBeNull();
        expect(safeHref("file:///etc/passwd")).toBeNull();
    });

    it("drops non-absolute and unparseable values", () => {
        expect(safeHref("//evil.example/@alice")).toBeNull();
        expect(safeHref("/@alice")).toBeNull();
        expect(safeHref("instance.example")).toBeNull();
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

describe("mastodon notifHref", () => {
    it("prefers the status URL, falls back to the account URL", () => {
        expect(
            notifHref({
                status_url: "https://instance.example/@bob/7",
                account_url: "https://instance.example/@bob",
            }),
        ).toBe("https://instance.example/@bob/7");
        expect(
            notifHref({
                status_url: "",
                account_url: "https://instance.example/@bob",
            }),
        ).toBe("https://instance.example/@bob");
    });

    it("yields null when every candidate URL is executable", () => {
        expect(
            notifHref({
                status_url: "javascript:alert(1)",
                account_url: "javascript:alert(2)",
            }),
        ).toBeNull();
        expect(notifHref({})).toBeNull();
        expect(notifHref(null)).toBeNull();
    });
});
