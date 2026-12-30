import {
    formatDate,
    formatRatingStars,
    normalizeRating,
    normalizeString,
    safeThumbnailSrc,
} from "../shared.js";

describe("recipe overview shared helpers", () => {
    it("normalizes strings consistently", () => {
        expect(normalizeString(null)).toBe("");
        expect(normalizeString(undefined)).toBe("");
        expect(normalizeString(42)).toBe("42");
        expect(normalizeString("  value  ")).toBe("value");
    });

    it("clamps and rounds ratings before formatting stars", () => {
        expect(normalizeRating(3.6)).toBe(4);
        expect(normalizeRating(-2)).toBe(0);
        expect(normalizeRating(99)).toBe(10);
        expect(normalizeRating("not-a-number")).toBe(0);
        expect(formatRatingStars(3)).toBe(
            `${"★".repeat(3)}${"☆".repeat(7)}`,
        );
    });

    it("returns an empty date label for an empty value", () => {
        expect(formatDate("")).toBe("");
    });
});

describe("safeThumbnailSrc", () => {
    it("accepts absolute http(s) URLs", () => {
        expect(safeThumbnailSrc("https://example.com/a.png")).toBe("https://example.com/a.png");
        expect(safeThumbnailSrc("http://example.com/a.png")).toBe("http://example.com/a.png");
        expect(safeThumbnailSrc("  https://example.com/a.png  ")).toBe("https://example.com/a.png");
    });

    it("accepts the server-generated /file/ attachment fallback", () => {
        expect(safeThumbnailSrc("/file/5/12")).toBe("/file/5/12");
    });

    it("refuses javascript:/data:/vbscript: and protocol-relative URLs", () => {
        expect(safeThumbnailSrc("javascript:alert(1)")).toBeNull();
        expect(safeThumbnailSrc("data:image/svg+xml;base64,PHN2Zz4=")).toBeNull();
        expect(safeThumbnailSrc("vbscript:msgbox")).toBeNull();
        expect(safeThumbnailSrc("//evil.example/pixel.png")).toBeNull();
    });

    it("refuses relative and malformed paths", () => {
        expect(safeThumbnailSrc("images/a.png")).toBeNull();
        expect(safeThumbnailSrc("/file/5")).toBeNull();
        expect(safeThumbnailSrc("/file/5/12/extra")).toBeNull();
        expect(safeThumbnailSrc("/api/secret")).toBeNull();
    });

    it("refuses control characters, over-long and non-string input", () => {
        expect(safeThumbnailSrc("https://example.com/\u0000a.png")).toBeNull();
        expect(safeThumbnailSrc("https://example.com/" + "a".repeat(3000))).toBeNull();
        expect(safeThumbnailSrc(null)).toBeNull();
        expect(safeThumbnailSrc(undefined)).toBeNull();
        expect(safeThumbnailSrc(42)).toBeNull();
        expect(safeThumbnailSrc("")).toBeNull();
    });
});
