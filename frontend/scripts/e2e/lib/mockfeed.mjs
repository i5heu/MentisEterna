// A local RSS 2.0 feed + article pages, served on 127.0.0.1 so the rss
// note type's refresh job can fetch real items during E2E runs. The app's
// SSRF dial guard refuses loopback addresses unless the server runs with
// MENTIS_RSS_ALLOW_PRIVATE_HOSTS=1 (the runner sets it).

import http from "node:http";

const ITEMS = [
    {
        title: "Mock Feed: Distributed Consensus Released",
        link: "ARTICLE_URL_1",
        description: "A new consensus algorithm promises fewer split brains in cloudy distributed systems.",
        guid: "mock-feed-item-1",
    },
    {
        title: "Mock Feed: EU Cloud Regulation Update",
        link: "ARTICLE_URL_2",
        description: "Brussels published new cloud infrastructure rules affecting EU operators.",
        guid: "mock-feed-item-2",
    },
    {
        title: "Mock Feed: Quantum Widget Breakthrough",
        link: "ARTICLE_URL_3",
        description: "Researchers demo a quantum widget with stable entanglement at room temperature.",
        guid: "mock-feed-item-3",
    },
];

function feedXml(baseUrl) {
    const esc = (s) =>
        s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
    const items = ITEMS.map(
        (it) => `    <item>
      <title>${esc(it.title)}</title>
      <link>${esc(baseUrl + "/" + it.link)}</link>
      <description>${esc(it.description)}</description>
      <guid isPermaLink="false">${esc(it.guid)}</guid>
      <pubDate>${new Date().toUTCString()}</pubDate>
    </item>`,
    ).join("\n");
    return `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Mock E2E Feed</title>
    <link>${esc(baseUrl)}/feed.xml</link>
    <description>Static feed for MentisEterna E2E tests</description>
${items}
  </channel>
</rss>`;
}

// A hostile feed for the item-link XSS regression case: whoever publishes a
// feed controls every <link> element, and the reader binds item URLs to
// <a :href> verbatim — so a javascript: link must be dropped server-side
// (pkg/notetype/rss/sanitize.go) and never render as an anchor.
const HOSTILE_ITEMS = [
    {
        title: "Hostile Feed: Evil Link Article",
        link: "javascript:fetch('/api/notes',{method:'POST'})",
        description: "Innocent text; the payload is entirely in the link.",
        guid: "hostile-feed-item-evil",
    },
    {
        title: "Hostile Feed: Good Link Article",
        link: "http://127.0.0.1:1/good-article",
        description: "Control item with a plain http link.",
        guid: "hostile-feed-item-good",
    },
];

function hostileFeedXml() {
    const esc = (s) =>
        s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
    const items = HOSTILE_ITEMS.map(
        (it) => `    <item>
      <title>${esc(it.title)}</title>
      <link>${esc(it.link)}</link>
      <description>${esc(it.description)}</description>
      <guid isPermaLink="false">${esc(it.guid)}</guid>
      <pubDate>${new Date().toUTCString()}</pubDate>
    </item>`,
    ).join("\n");
    return `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Hostile E2E Feed</title>
    <description>Feed with executable-scheme item links for the XSS regression</description>
${items}
  </channel>
</rss>`;
}

export async function startMockFeed({ log = () => {} } = {}) {
    const server = http.createServer((req, res) => {
        const url = new URL(req.url, "http://127.0.0.1");
        if (url.pathname === "/feed.xml") {
            res.writeHead(200, { "content-type": "application/rss+xml" });
            res.end(feedXml(`http://127.0.0.1:${server.address().port}`));
            return;
        }
        if (url.pathname === "/hostile-feed.xml") {
            res.writeHead(200, { "content-type": "application/rss+xml" });
            res.end(hostileFeedXml());
            return;
        }
        const item = ITEMS.find((it) => url.pathname === "/" + it.link);
        if (item) {
            res.writeHead(200, { "content-type": "text/html" });
            res.end(
                `<html><body><article><h1>${item.title}</h1>` +
                    `<p>${item.description}</p><p>Full content paragraph with plenty of words ` +
                    `for the extractor to chew on. The quick brown fox jumps over the lazy dog.</p>` +
                    `</article></body></html>`,
            );
            return;
        }
        res.writeHead(404);
        res.end("not found");
    });
    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    const port = server.address().port;
    const baseUrl = `http://127.0.0.1:${port}`;
    log(`[e2e] mock feed listening on ${baseUrl}`);
    return {
        baseUrl,
        feedUrl: `${baseUrl}/feed.xml`,
        hostileFeedUrl: `${baseUrl}/hostile-feed.xml`,
        hostileItemTitles: HOSTILE_ITEMS.map((i) => i.title),
        itemTitles: ITEMS.map((i) => i.title),
        stop() {
            server.close();
        },
    };
}
