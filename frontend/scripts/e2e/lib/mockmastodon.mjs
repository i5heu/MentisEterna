// A minimal mock Mastodon instance served on 127.0.0.1 so the mastodon note
// type can post statuses, fetch notifications, and run the OAuth
// authorization-code login during E2E runs. The app's SSRF dial guard
// refuses loopback addresses unless the server runs with
// MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS=1 (the runner sets it).

import http from "node:http";

export async function startMockMastodon({ log = () => {} } = {}) {
    const posts = [];
    const auths = [];
    const apps = []; // registered app payloads (POST /api/v1/apps form)
    const authorizeCalls = []; // /oauth/authorize query params
    const tokenRequests = []; // /oauth/token form payloads

    const server = http.createServer((req, res) => {
        let body = "";
        req.on("data", (c) => (body += c));
        req.on("end", () => {
            const url = new URL(req.url, `http://127.0.0.1:${server.address().port}`);
            const respondJSON = (obj, status = 200) => {
                res.writeHead(status, { "content-type": "application/json" });
                res.end(JSON.stringify(obj));
            };

            // --- OAuth authorization-code flow ---
            if (url.pathname === "/api/v1/apps" && req.method === "POST") {
                const form = new URLSearchParams(body);
                const app = {
                    client_name: form.get("client_name"),
                    redirect_uris: form.get("redirect_uris"),
                    scopes: form.get("scopes"),
                    website: form.get("website"),
                };
                apps.push(app);
                respondJSON({
                    id: "mock-app-1",
                    client_id: "mock-client-id",
                    client_secret: "mock-client-secret",
                    name: app.client_name,
                });
                return;
            }

            if (url.pathname === "/oauth/authorize") {
                const q = Object.fromEntries(url.searchParams);
                authorizeCalls.push(q);
                if (q.client_id !== "mock-client-id" || q.response_type !== "code") {
                    respondJSON({ error: "invalid_client" }, 400);
                    return;
                }
                // A real instance shows a consent page here; the mock
                // auto-consents and bounces straight back to the app.
                const target = new URL(q.redirect_uri);
                target.searchParams.set("code", "mock-auth-code");
                target.searchParams.set("state", q.state || "");
                res.writeHead(302, { location: target.toString() });
                res.end();
                return;
            }

            if (url.pathname === "/oauth/token" && req.method === "POST") {
                const form = new URLSearchParams(body);
                const payload = Object.fromEntries(form);
                tokenRequests.push(payload);
                if (
                    payload.client_id !== "mock-client-id" ||
                    payload.client_secret !== "mock-client-secret" ||
                    payload.grant_type !== "authorization_code" ||
                    payload.code !== "mock-auth-code"
                ) {
                    respondJSON(
                        { error: "invalid_grant", error_description: "bad exchange" },
                        400,
                    );
                    return;
                }
                respondJSON({
                    access_token: "e2e-oauth-token",
                    token_type: "Bearer",
                    scope: payload.scope || "",
                });
                return;
            }

            if (url.pathname.startsWith("/api/v1/")) {
                auths.push(req.headers.authorization || "");
            }

            if (url.pathname.startsWith("/api/v1/accounts/verify_credentials")) {
                respondJSON({
                    id: "1",
                    username: "tester",
                    acct: "tester@masto.example",
                    display_name: "Mock Tester",
                    url: "http://masto.example/@tester",
                    avatar: "",
                });
                return;
            }

            if (url.pathname.startsWith("/api/v1/statuses") && req.method === "POST") {
                const payload = JSON.parse(body || "{}");
                posts.push(payload);
                respondJSON({
                    id: String(posts.length),
                    url: `http://masto.example/@tester/${posts.length}`,
                    content: `<p>${payload.status || ""}</p>`,
                    visibility: payload.visibility || "public",
                    created_at: new Date().toISOString(),
                });
                return;
            }

            if (url.pathname.startsWith("/api/v1/notifications")) {
                respondJSON([
                    {
                        id: "mn-mention-1",
                        type: "mention",
                        created_at: "2026-06-01T11:00:00.000Z",
                        account: {
                            id: "2", username: "bob", acct: "bob@masto.example",
                            display_name: "Bob Frommock", url: "http://masto.example/@bob",
                            avatar: "",
                        },
                        status: {
                            id: "s7", url: "http://masto.example/@bob/7",
                            content: "<p>Hello <b>brave</b> tester &amp; welcome!</p>",
                            visibility: "public", created_at: "2026-06-01T11:00:00.000Z",
                        },
                    },
                    {
                        id: "mn-follow-1",
                        type: "follow",
                        created_at: "2026-06-01T10:00:00.000Z",
                        account: {
                            id: "3", username: "carol", acct: "carol@masto.example",
                            display_name: "Carol", url: "http://masto.example/@carol",
                            avatar: "",
                        },
                    },
                ]);
                return;
            }

            respondJSON({}, 404);
        });
    });

    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    const baseUrl = `http://127.0.0.1:${server.address().port}`;
    log(`[e2e] mock mastodon listening on ${baseUrl}`);
    return {
        baseUrl,
        getPosts: () => [...posts],
        getAuths: () => [...auths],
        getApps: () => [...apps],
        getAuthorizeCalls: () => [...authorizeCalls],
        getTokenRequests: () => [...tokenRequests],
        stop() {
            return new Promise((r) => server.close(r));
        },
    };
}
