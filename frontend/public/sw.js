const CACHE_NAME = "mentisterna-v2";
const APP_SHELL = ["/", "/index.html"];

// Cacheable static assets: ONLY the build output's hashed asset directories
// and the web manifest. Every other same-origin GET — every API route
// (/session, /oauth/*, /ingest/*, /notes/*, /files/*, /jobs/*, /system/*,
// /devices, /mcp, /ws, ...) and any unknown path — is never intercepted:
// the network is the only source. This is an allowlist, not a blocklist of
// known API prefixes, so a newly added authenticated route can never
// accidentally become cacheable.
const STATIC_ASSET = /^\/(assets|icons)\/[A-Za-z0-9._-]+$|^\/manifest\.webmanifest$/;

function isNoStore(response) {
  const cc = response.headers.get("cache-control") || "";
  return /(^|,)\s*no-store\s*(,|$)/i.test(cc);
}

// The offline shell may only be pinned from a successful HTML page that the
// server did not mark no-store: an authenticated no-store page (OAuth
// completion, an error page) must never become the cached app shell.
function isCacheableShell(response) {
  if (!response.ok) return false;
  const type = response.headers.get("content-type") || "";
  return type.includes("text/html") && !isNoStore(response);
}

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(APP_SHELL))
      .then(() => self.skipWaiting()),
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k))),
      )
      .then(() => self.clients.claim()),
  );
});

self.addEventListener("fetch", (event) => {
  const { request } = event;
  if (request.method !== "GET") return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;

  // SPA navigations: network-first, fall back to the cached shell offline.
  if (request.mode === "navigate") {
    event.respondWith(
      fetch(request)
        .then((response) => {
          if (isCacheableShell(response)) {
            const copy = response.clone();
            caches.open(CACHE_NAME).then((cache) => cache.put("/index.html", copy));
          }
          return response;
        })
        .catch(() => caches.match("/index.html")),
    );
    return;
  }

  // Hashed static assets only: cache-first (immutable names) for fast
  // reloads + offline shell. no-store responses are never cached.
  if (STATIC_ASSET.test(url.pathname)) {
    event.respondWith(
      caches.match(request).then(
        (cached) =>
          cached ||
          fetch(request).then((response) => {
            if (response.ok && !isNoStore(response)) {
              const copy = response.clone();
              caches.open(CACHE_NAME).then((cache) => cache.put(request, copy));
            }
            return response;
          }),
      ),
    );
  }
  // Everything else falls through untouched: network only, never cached.
});
