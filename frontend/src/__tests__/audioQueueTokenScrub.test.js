// Recorder ingest-token URL scrub: the ?token= credential must be read AND
// scrubbed from the address bar in one synchronous step at setup, so a
// permanent credential never lingers in history entries, proxy logs, or
// screenshots — and nothing may re-add it afterwards.
//
// jest runs in the node environment and cannot mount .vue components, so
// this drives the exact helper RecordAudioView.vue calls at setup top level
// (consumeIngestTokenFromURL) through a faithful location/history fake, plus
// a wiring guard that the view actually uses it before any mount hook.

import { jest } from "@jest/globals";
import { readFileSync } from "fs";
import { join } from "path";
import { consumeIngestTokenFromURL } from "../audio/audioQueue.js";

// A minimal browser location/history pair: replaceState applies the new URL
// to the location, like a real browser would.
function fakeBrowser(url) {
    const location = {
        href: url,
        get search() {
            return new URL(this.href).search;
        },
    };
    const history = {
        replaceState: jest.fn((_state, _title, next) => {
            location.href = new URL(next, location.href).href;
        }),
    };
    return { location, history };
}

describe("recorder ingest token URL scrub", () => {
    test("boot sequence: the token is returned and the URL no longer contains it", () => {
        const { location, history } = fakeBrowser(
            "https://app.example/recordaudio/5?token=secret-token-123&parent=5#frag",
        );

        const token = consumeIngestTokenFromURL(location, history);

        expect(token).toBe("secret-token-123");
        expect(history.replaceState).toHaveBeenCalledTimes(1);
        // Other query params and the hash survive; the credential is gone.
        expect(location.href).toBe("https://app.example/recordaudio/5?parent=5#frag");
        expect(location.href).not.toContain("token");
        expect(location.search).not.toContain("secret-token-123");
    });

    test("no token in the URL: nothing is scrubbed and an empty token is returned", () => {
        const { location, history } = fakeBrowser("https://app.example/recordaudio/5");

        expect(consumeIngestTokenFromURL(location, history)).toBe("");
        expect(history.replaceState).not.toHaveBeenCalled();
        expect(location.href).toBe("https://app.example/recordaudio/5");
    });

    test("scrubbing is best-effort: a throwing replaceState still returns the token", () => {
        const { location, history } = fakeBrowser(
            "https://app.example/recordaudio/5?token=abc",
        );
        history.replaceState.mockImplementation(() => {
            throw new Error("denied");
        });

        expect(consumeIngestTokenFromURL(location, history)).toBe("abc");
    });

    test("RecordAudioView.vue consumes and scrubs the token at setup top level, before mount", () => {
        const src = readFileSync(join(__dirname, "../views/RecordAudioView.vue"), "utf8");

        // The view must use the single-step helper (read + scrub together)...
        const consumeIdx = src.indexOf("consumeIngestTokenFromURL(window.location, history)");
        expect(consumeIdx).toBeGreaterThanOrEqual(0);
        // ...at setup top level, before any mount hook runs (so the token
        // never survives into the first render).
        const mountIdx = src.indexOf("onMounted(");
        expect(mountIdx).toBeGreaterThanOrEqual(0);
        expect(consumeIdx).toBeLessThan(mountIdx);
    });
});
