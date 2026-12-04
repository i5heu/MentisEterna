import { redirectBaseMismatch } from "../oauth.js";

describe("mastodon redirectBaseMismatch", () => {
    it("returns null when the registered base matches the tab origin", () => {
        expect(
            redirectBaseMismatch("https://notes.example.org", "https://notes.example.org"),
        ).toBeNull();
        // Default ports fold away — https://host:443 is https://host.
        expect(
            redirectBaseMismatch("https://notes.example.org", "https://notes.example.org:443"),
        ).toBeNull();
        expect(
            redirectBaseMismatch("http://localhost:8080", "http://localhost:8080/"),
        ).toBeNull();
    });

    it("returns the registered base when it differs — the missing-port case", () => {
        // The exact bug: app served on :8443, public_base_url without the port.
        expect(
            redirectBaseMismatch("https://notes.example.org:8443", "https://notes.example.org"),
        ).toBe("https://notes.example.org");
        expect(
            redirectBaseMismatch("http://localhost:8080", "https://notes.example.org"),
        ).toBe("https://notes.example.org");
        // Scheme differences count too.
        expect(
            redirectBaseMismatch("https://notes.example.org", "http://notes.example.org:8080"),
        ).toBe("http://notes.example.org:8080");
    });

    it("returns null for unusable inputs — nothing to compare", () => {
        expect(redirectBaseMismatch("https://notes.example.org", "")).toBeNull();
        expect(redirectBaseMismatch("", "https://notes.example.org")).toBeNull();
        expect(redirectBaseMismatch("https://notes.example.org", null)).toBeNull();
        expect(redirectBaseMismatch(null, "https://notes.example.org")).toBeNull();
        expect(redirectBaseMismatch("https://notes.example.org", "javascript:alert(1)")).toBeNull();
        expect(redirectBaseMismatch("javascript:alert(1)", "https://notes.example.org")).toBeNull();
        expect(redirectBaseMismatch("https://notes.example.org", "notes.example.org")).toBeNull();
    });
});
