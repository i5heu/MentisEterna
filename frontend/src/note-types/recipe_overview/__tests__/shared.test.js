import {
    formatDate,
    formatRatingStars,
    normalizeRating,
    normalizeString,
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
