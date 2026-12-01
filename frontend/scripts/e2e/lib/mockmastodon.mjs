// A minimal mock Mastodon instance served on 127.0.0.1 so the mastodon note
// type can post statuses and fetch notifications during E2E runs. The app's
// SSRF dial guard refuses loopback addresses unless the server runs with
// MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS=1 (the runner sets it).

import http from "node:http";

export async function startMockMastodon({ log = () => {} } = {}) {
    const posts = [];
    const auths = [];

    const server = http.createServer((req, res) => {
        let body = "";
        req.on("data", (c) => (body += c));
        req.on("end", () => {
            if (req.url.startsWith("/api/v1/")) {
                auths.push(req.headers.authorization || "");
            }
            res.writeHead(200, { "content-type": "application/json" });

            if (req.url.startsWith("/api/v1/accounts/verify_credentials")) {
                res.end(JSON.stringify({
                    id: "1",
                    username: "tester",
                    acct: "tester@masto.example",
                    display_name: "Mock Tester",
                    url: "http://masto.example/@tester",
                    avatar: "",
                }));
                return;
            }

            if (req.url.startsWith("/api/v1/statuses") && req.method === "POST") {
                const payload = JSON.parse(body || "{}");
                posts.push(payload);
                res.end(JSON.stringify({
                    id: String(posts.length),
                    url: `http://masto.example/@tester/${posts.length}`,
                    content: `<p>${payload.status || ""}</p>`,
                    visibility: payload.visibility || "public",
                    created_at: new Date().toISOString(),
                }));
                return;
            }

            if (req.url.startsWith("/api/v1/notifications")) {
                res.end(JSON.stringify([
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
                ]));
                return;
            }

            res.writeHead(404, { "content-type": "application/json" });
            res.end("{}");
        });
    });

    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    const baseUrl = `http://127.0.0.1:${server.address().port}`;
    log(`[e2e] mock mastodon listening on ${baseUrl}`);
    return {
        baseUrl,
        getPosts: () => [...posts],
        getAuths: () => [...auths],
        stop() {
            return new Promise((r) => server.close(r));
        },
    };
}
