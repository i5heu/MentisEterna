import { formatBytes } from "../format.js";

describe("formatBytes", () => {
    it("handles missing, negative, and zero values", () => {
        expect(formatBytes(null)).toBe("N/A");
        expect(formatBytes(undefined)).toBe("N/A");
        expect(formatBytes(-1)).toBe("N/A");
        expect(formatBytes(0)).toBe("0 B");
    });

    it("formats binary units with the existing precision rules", () => {
        expect(formatBytes(1)).toBe("1.0 B");
        expect(formatBytes(1023)).toBe("1023 B");
        expect(formatBytes(1024)).toBe("1.0 KB");
        expect(formatBytes(1536)).toBe("1.5 KB");
        expect(formatBytes(1024 * 1024)).toBe("1.0 MB");
        expect(formatBytes(10 * 1024 * 1024)).toBe("10 MB");
    });
});
