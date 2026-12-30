/**
 * Service-worker cache-scope tests (B.2/M-7 + coverage-gap finding).
 *
 * sw.js is a plain script (no exports), so the suite loads its source into a
 * sandboxed function with mocked self/caches/fetch/URL globals and drives
 * synthetic fetch events through the registered listener.
 */
import fs from "node:fs";
import path from "node:path";

const SW_SOURCE = fs.readFileSync(path.join(__dirname, "../../public/sw.js"), "utf8");

function makeResponse({ ok = true, type = "text/html", cacheControl = "", url = "" } = {}) {
    const headers = {
        get: (name) => {
            const key = String(name).toLowerCase();
            if (key === "content-type") return type;
            if (key === "cache-control") return cacheControl;
            return null;
        },
    };
    return {
        ok,
        url,
        headers,
        clone() {
            return makeResponse({ ok, type, cacheControl, url });
        },
    };
}

function loadSW({ fetchImpl } = {}) {
    const listeners = {};
    const store = new Map(); // cache key (string) -> response
    const keyOf = (key) => (typeof key === "string" ? key : key.url);

    const cacheObject = {
        addAll: jest.fn(async () => {}),
        put: jest.fn(async (key, response) => {
            store.set(keyOf(key), response);
        }),
        match: jest.fn(async (key) => store.get(keyOf(key))),
    };
    const caches = {
        open: jest.fn(async () => cacheObject),
        keys: jest.fn(async () => ["mentisterna-v2"]),
        delete: jest.fn(async () => true),
        match: jest.fn(async (key) => store.get(keyOf(key))),
    };
    const self = {
        addEventListener: (type, fn) => {
            listeners[type] = fn;
        },
        skipWaiting: () => Promise.resolve(),
        clients: { claim: () => Promise.resolve() },
        location: { origin: "https://app.example" },
    };
    const fetchMock =
        fetchImpl || jest.fn(async () => makeResponse({ ok: true, type: "text/html" }));
    // sw.js references self/caches/fetch/URL as globals; shadow them as
    // function parameters so the sandbox never touches the real ones.
    const factory = new Function("self", "caches", "fetch", "URL", SW_SOURCE);
    factory(self, caches, fetchMock, URL);

    const dispatch = (request) => {
        const event = {
            request,
            respondWith: jest.fn(),
            waitUntil: jest.fn(),
        };
        listeners.fetch(event);
        return event;
    };
    return { dispatch, caches, cacheObject, store, fetchMock };
}

const get = (url, mode = "same-origin") => ({
    method: "GET",
    url,
    mode,
    headers: { get: () => null },
});

describe("sw.js cache scope", () => {
    it("never intercepts API/auth routes (allowlist, not blocklist)", () => {
        const { dispatch, fetchMock } = loadSW();
        const paths = [
            "/session",
            "/login",
            "/oauth/mastodon/callback",
            "/ingest/token",
            "/ingest/web",
            "/notes",
            "/notes/5",
            "/notes/chat",
            "/note-types",
            "/files",
            "/file/2/9",
            "/jobs",
            "/jobs/stats",
            "/backup/trigger",
            "/system/stats",
            "/devices",
            "/mcp",
            "/ws",
            "/webauthn/login/begin",
            "/tags",
            "/maintenance/reindex",
            "/recordaudio",
            "/chunked/upload",
            "/totally-unknown-route",
        ];
        for (const p of paths) {
            const event = dispatch(get("https://app.example" + p));
            expect(event.respondWith).not.toHaveBeenCalled();
        }
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it("never intercepts note deep-links whose slug matches an asset extension", () => {
        // Coverage-gap finding: a title-controlled slug like report.js must
        // not fall into the static-asset cache branch.
        const { dispatch, fetchMock } = loadSW();
        for (const p of ["/note/5/report.js", "/note/5/pic.png", "/notes/7/body.css"]) {
            const event = dispatch(get("https://app.example" + p, "navigate"));
            // Navigations ARE handled (network-first) but must not be served
            // cache-first as assets; the key assertion is below for
            // subresource-style requests.
            expect(event.respondWith).toHaveBeenCalled();
        }
        const subresource = dispatch(get("https://app.example/note/5/report.js"));
        expect(subresource.respondWith).not.toHaveBeenCalled();
        // Only the three navigations above may have hit the network; the
        // subresource-style request must not be intercepted at all.
        expect(fetchMock).toHaveBeenCalledTimes(3);
    });

    it("caches a successful HTML navigation as the offline shell", async () => {
        const response = makeResponse({ ok: true, type: "text/html; charset=utf-8" });
        const { dispatch, fetchMock, store } = loadSW({
            fetchImpl: jest.fn(async () => response),
        });
        const event = dispatch(get("https://app.example/note/5/some-note", "navigate"));
        await event.respondWith.mock.calls[0][0];
        await Promise.resolve();
        expect(store.has("/index.html")).toBe(true);
        expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it("does not cache no-store navigations as the shell (M-7/B.2)", async () => {
        const response = makeResponse({
            ok: true,
            type: "text/html",
            cacheControl: "no-store",
        });
        const { dispatch, store } = loadSW({ fetchImpl: jest.fn(async () => response) });
        const event = dispatch(get("https://app.example/oauth/mastodon/callback", "navigate"));
        await event.respondWith.mock.calls[0][0];
        await Promise.resolve();
        expect(store.has("/index.html")).toBe(false);
    });

    it("does not cache failed or non-HTML navigations as the shell", async () => {
        for (const response of [
            makeResponse({ ok: false, type: "text/html" }),
            makeResponse({ ok: true, type: "application/json" }),
        ]) {
            const { dispatch, store } = loadSW({ fetchImpl: jest.fn(async () => response) });
            const event = dispatch(get("https://app.example/x", "navigate"));
            await event.respondWith.mock.calls[0][0];
            await Promise.resolve();
            expect(store.has("/index.html")).toBe(false);
        }
    });

    it("falls back to the cached shell when the navigation network fails", async () => {
        const shell = makeResponse({ ok: true, type: "text/html" });
        const { dispatch, store } = loadSW({
            fetchImpl: jest.fn(async () => {
                throw new Error("offline");
            }),
        });
        store.set("/index.html", shell);
        const event = dispatch(get("https://app.example/note/5", "navigate"));
        const result = await event.respondWith.mock.calls[0][0];
        expect(result).toBe(shell);
    });

    it("serves hashed static assets cache-first and caches ok responses", async () => {
        const response = makeResponse({ ok: true, type: "application/javascript" });
        const fetchImpl = jest.fn(async () => response);
        const { dispatch, fetchMock, store } = loadSW({ fetchImpl });
        const request = get("https://app.example/assets/app-B8E0fkLp.js");
        const first = dispatch(request);
        await first.respondWith.mock.calls[0][0];
        await Promise.resolve();
        expect(fetchMock).toHaveBeenCalledTimes(1);
        expect(store.has("https://app.example/assets/app-B8E0fkLp.js")).toBe(true);

        // Second request: served from cache, no network. The cached entry is
        // the stored clone, so assert on content + the network count.
        const second = dispatch(get("https://app.example/assets/app-B8E0fkLp.js"));
        const cached = await second.respondWith.mock.calls[0][0];
        expect(cached.ok).toBe(true);
        expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it("does not cache no-store static asset responses", async () => {
        const response = makeResponse({
            ok: true,
            type: "application/javascript",
            cacheControl: "no-store",
        });
        const { dispatch, store } = loadSW({ fetchImpl: jest.fn(async () => response) });
        const event = dispatch(get("https://app.example/assets/app-B8E0fkLp.js"));
        await event.respondWith.mock.calls[0][0];
        await Promise.resolve();
        expect(store.size).toBe(0);
    });

    it("ignores cross-origin and non-GET requests", () => {
        const { dispatch, fetchMock } = loadSW();
        const crossOrigin = dispatch(get("https://evil.example/assets/x.js"));
        expect(crossOrigin.respondWith).not.toHaveBeenCalled();
        const post = dispatch({
            method: "POST",
            url: "https://app.example/assets/x.js",
            mode: "same-origin",
        });
        expect(post.respondWith).not.toHaveBeenCalled();
        expect(fetchMock).not.toHaveBeenCalled();
    });
});
