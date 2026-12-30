# MentisEterna — Red-Team / Vulnerability Assessment

**Date:** 2026-12-30
**Target:** `/home/ubuntu/MentisEterna` only (Go backend + Vue 3 frontend + browser extension). No other repo or service was tested; all live PoCs ran against a throwaway local instance (temp DB, `127.0.0.1:18099`) that was shut down and deleted afterwards. The repo working tree was not modified (`git status` clean).
**Method:** 10 parallel read-only deep-dives (auth/CSRF, injection, SSRF/URL trust, media/uploads, backup crypto, device channel, MCP/tunnel/ingest, frontend XSS, browser extension, plugins/jobs) plus independent first-hand verification of every high-value claim, `govulncheck` + `npm audit` dependency scans, and live end-to-end PoCs for the top findings.

---

## Executive summary

The security posture is **above average for a self-hosted personal app**: SQL is fully parameterized, there is no shell-exec injection, the SSRF guards are dial-time/post-DNS, stored-XSS defenses are layered (content-sniffed MIME, inline whitelist without SVG/HTML, `attachment` + restrictive CSP, `markdown-it html:false`, `validateLink`, escaping everywhere, strict CSP), CSRF is anchored to a config-fixed origin allowlist with host-only SameSite=Lax cookies, and all bearer tokens are compared in constant time. `govulncheck` finds **zero reachable vulnerabilities**.

No critical unauthenticated RCE or auth bypass was found. The real problems are:

1. **An authenticated arbitrary-file-overwrite primitive** in the recipe `print_recipe` action (`device_path`) — confirmed live; can destroy `mentis.db`/`config.toml` or plant content in shell-startup files.
2. **Live secrets sitting world-readable in the repo working tree** (`.env`, `start.sh`) plus the production `mentis.db` — not git-tracked, but one directory copy away from total compromise.
3. **The `high_private` privacy guarantee is not enforced** on title/auto-tag/subtask/embedding LLM egress — the documented "a remote LLM provider never receives content of a high_private note" holds only for chat/RSS/MCP paths.
4. **Several denial-of-service primitives**, two of them unauthenticated (WebAuthn session-store growth) or lockout-based (MCP throttle poisoning the legitimate client).

**Round 2 (deep verification, same day) escalated three findings with live end-to-end PoCs and added new ones.** The file-write primitive chains into **same-origin stored XSS with confirmed execution in headless Chromium** (H-1); the `high_private` egress gap was **reproduced live** — a private note's body reached the configured LLM backend 4× within seconds (H-3); and the device-identity flaw was **exploited end-to-end including a cross-user registry takeover and message destruction** (M-5). New round-2 findings include: a tracked test script that resets the admin password to a committed value in the production DB (H-4), login-throttle lockout of the legitimate user (M-6, PoC'd), service-worker cache poisoning of `no-store` responses (M-7), unauthenticated Argon2 memory amplification on `/login` (M-8), and an insecure default container deployment (M-9). Full evidence in the **Round-2 addendum** at the end of this document.

---

## Findings overview

| ID | Severity | Finding | Where | Verified |
|----|----------|---------|-------|----------|
| H-1 | HIGH | Arbitrary file overwrite via `print_recipe` `device_path` → chains into stored XSS | `pkg/notetype/recipe/recipe.go:422-425,464-465` → `pkg/printer/printer.go:653-654` | **Live PoC incl. browser execution** |
| H-2 | HIGH | Live secrets world-readable in working tree (`.env`, `start.sh`, `mentis.db`) | repo root | Verified (git-clean, mode 644) |
| H-3 | HIGH | `high_private` not enforced on title/tags/subtasks/embeddings/chat egress | `internal/server/tasks.go`, `notes_tags.go`, `subtasks.go`, `chat.go:140`; `internal/llm/usage.go:52-56` | **Live PoC** |
| H-4 | HIGH | Tracked `scripts/test_search.py` resets admin password to committed `testpass123` in the default production DB | `scripts/test_search.py:176-206,707-713` + legacy SHA-512 acceptance | Code-verified |
| M-1 | MEDIUM | Unauthenticated memory-exhaustion DoS via WebAuthn session store | `internal/server/webauthn.go:66-84,202-222` | **Live PoC + white-box (81 MiB/200k entries)** |
| M-2 | MEDIUM | MCP throttle locks out legitimate clients; tunnel shares one bucket | `internal/server/mcp.go:134-144`, `internal/mcptunnel/mcptunnel.go:573-574` | **Live PoC** |
| M-3 | MEDIUM | RSS/Mastodon SSRF guards omit CGNAT `100.64.0.0/10` + multicast | `pkg/notetype/rss/fetch.go:59-60`, `pkg/notetype/mastodon/client.go:69-70` vs `internal/llm/ssrf.go:57-66` | Code-verified + Go semantics PoC |
| M-4 | MEDIUM | Static `INGEST_TOKEN` transits in recorder URL (`?token=`) | `frontend/src/views/RecordAudioView.vue:100-102`, `frontend/src/audio/audioQueue.js:56-58` | Code-verified |
| M-5 | MEDIUM | Device identity is claim-based (`device.hello` no PoP; cross-user registry upsert; ack uses claimed id) | `internal/server/live.go:405-450`, `internal/server/live_device_queue.go:114-120,223` | **Live PoC (full chain incl. cross-user takeover)** |
| M-6 | MEDIUM | Login throttle locks out the legitimate user (username-keyed, check-before-verify) | `internal/server/login_throttle.go`, `internal/server/auth.go:107-125` | **Live PoC** |
| M-7 | MEDIUM | Service worker caches any navigation response (incl. `no-store` OAuth page / `/ingest/token`) as the app shell | `frontend/public/sw.js:36-47` | Code-verified |
| M-8 | MEDIUM | Unauthenticated Argon2 memory/CPU amplification via concurrent `/login` (64 MiB/verify, no cap) | `internal/db/password_hash.go:15-22`, `internal/server/auth.go:107-125` | Code-verified |
| M-9 | MEDIUM | Default container deployment: plaintext HTTP on 0.0.0.0, non-Secure cookie, Host-check off, root user | `compose.yaml:9`, `config.container.toml`, `internal/server/config.go:52-54,69,102`, `Dockerfile` | Code-verified |
| L-1…L-20 | LOW/INFO | See "Lower-severity findings" and the Round-2 addendum (B.6–B.15) | — | mixed |

---

## High-severity findings

### H-1 — Arbitrary file overwrite via recipe `print_recipe` action (`device_path`) — **live PoC confirmed**

**Chain:** `POST /notes/{id}/actions/print_recipe` (session-authenticated) → `handlePluginActionV2` → `RecipePlugin.HandleAction` → `printRecipe` reads `DevicePath string \`json:"device_path"\`` straight from the request JSON (`recipe.go:422-425`) → `printer.NewFilePrinter(pr.DevicePath)` (`recipe.go:464-465`) → `os.OpenFile(devicePath, os.O_WRONLY, 0)` (`printer.go:653-654`, no allowlist, no `O_TRUNC`/`O_CREATE` checks) → `SendAndCut` writes the ESC/POS receipt at offset 0.

**Live PoC (throwaway local server):**
```
$ echo "ORIGINAL-CONTENT-DO-NOT-TOUCH" > /tmp/mentis-poc/target.txt
$ curl -X POST .../notes/1/actions/print_recipe -d '{"params":{"device_path":"/tmp/mentis-poc/target.txt"}}'
{"device":"/tmp/mentis-poc/target.txt","printed":true}
$ head -c 120 /tmp/mentis-poc/target.txt | xxd
00000000: 1b40 1b74 001b 2118 1b45 011b 4701 1b61  .@.t..!..E..G..a
00000010: 0150 6f43 2052 6563 6970 650a ...        .PoC Recipe..
$ grep -c ORIGINAL-CONTENT /tmp/mentis-poc/target.txt   # → 0 (destroyed)
```
The written content is **semi-controlled**: note title, body and ingredient names pass through the codepage encoder, which preserves printable ASCII (only control chars `<0x20` are mapped to `?`).

**Impact:** any session/token holder can overwrite the beginning of any file writable by the server user — `mentis.db` (total data loss), `config.toml`, `~/.bashrc`/`~/.ssh/authorized_keys` (code execution on next login where permissions allow), or `FrontEndDist/index.html` (which the SPA handler serves as HTML and even adds a CSP nonce to inline `<script>` tags — a stored-XSS chain). Browser cross-site POST is blocked by the origin check, so this needs a session/bearer token; in a single-user app that is "only" the owner or anyone who steals a 24 h token — but the impact is destruction of the entire archive.

**Fix:** delete `device_path` from the action params (printer selection is already config-driven via `printer.FindPrinter()`); if kept, allowlist `^/dev/usb/lp[0-9]+$` or the configured `[printer] device` and reject everything else. Also mark the action `Dangerous: true` in the manifest.

### H-2 — Live secrets world-readable in the repo working tree

- `.env` (mode `644`) contains `BACKUP_ENCRYPTION_KEY` (hex AES-256 key) and a `MEDIA_S3_ENDPOINTS` JSON with an S3 `access_key_id`/`secret_access_key` pair.
- `start.sh` (mode `755`) exports a **second** S3 keypair (AWS-style `AKIA…` access key id), the same `BACKUP_ENCRYPTION_KEY`, and `INGEST_TOKEN` (a short human-looking string).
- `mentis.db` (44 MB, mode `644`) — the production database with all notes, plaintext session tokens, media AES keys, and the `secrets` table — sits in the repo root; `config.toml` too.

**Verified:** none of these are git-tracked and none appear in git history (`git ls-files`, `git log --all` clean; `.gitignore` covers them), so this is **not** a leaked-history critical. But anyone who obtains the directory (zip, backup, CI artifact, another local user — files are world-readable) gets: decryption of every S3 backup (full DB incl. session tokens and media keys), read/write/delete on the bucket, and forgeable ingest notes.

**Fix:** rotate all four secrets (two distinct S3 keypairs exist), `chmod 600`, move secrets out of the repo tree into a secret manager/env-only deployment, and keep the production DB outside the source directory.

### H-3 — `high_private` guarantee not enforced on title / auto-tags / subtasks / embeddings egress

The documented contract (`internal/db/migrate_notes.go:109`, AGENTS.md, the 🔒 UI) is *"a remote LLM provider never receives content of a high_private note."* Enforcement exists only for the wired usages via `ResolveChatForNotes` (`pkg/notetype/llminferencer/privacy.go:85-90`, downgrades only `SourceNote` bindings) plus archive chat and the MCP tools. Verified by grep: **`high_private` appears nowhere in `internal/server/tasks.go`, `notes_tags.go`, `subtasks.go`, or `note_service.go`.**

- `title`, `tags`, `subtasks` are `Wired: false` (`internal/llm/usage.go:52-56`) → they always use the config.toml clients (`s.titleClient` etc.), which `config.default.toml` explicitly documents as able to point at **external hosted providers** (tier `base_url` + API keys).
- Note save sets `generateTitle: !userProvidedTitle, titleBody: resolvedBody, autoTags: true` unconditionally (`internal/server/notes.go:389-391`); `generateTitleForNoteContext` (`tasks.go:134-160`) sends the full body with no privacy check; `refreshAllAutoTagsTask` iterates **all** notes; `syncEmbeddingTask` sends note/OCR/STT content to the configured embedder; recipe-category classification embeds ingredient names for all recipes.

**Precondition (stated precisely):** in the intended deployment (remote provider configured via the `llm_inferencer` note, config.toml pointing at a local LLM) these paths stay local and the flag holds. The guarantee breaks when an operator points config.toml `[llm]`/tiers at a remote backend — a configuration the shipped template explicitly supports — because then private note bodies leave the machine on every save, with no warning (unlike chat, which reports `private_excluded`).

**Fix:** check `NoteIsHighPrivate` in `recordNoteEffectsTx`/`dispatchNoteEffects` and inside each task (skip or force-local); add `high_private = 0` to the `refreshAllAutoTagsTask` / reindex / recipe-category queries; document the config.toml-remote caveat in the privacy UI.

---

## Medium-severity findings

### M-1 — Unauthenticated memory-exhaustion DoS via WebAuthn session store — **live PoC confirmed**

`webAuthnSessionStore.Set` (`internal/server/webauthn.go:66-70`) inserts into a plain map with a 5-minute `Expires` that is only honored lazily in `Get` — which runs solely on `/finish` with the matching cookie. There is no janitor. The public, unthrottled `GET /webauthn/login/begin` (`webauthn.go:202-222`) calls `Set` on every request.

**Live PoC:** three unauthenticated `curl` requests each returned `200` with a fresh `Set-Cookie: wa_sid=…` — i.e., three permanent map entries. An attacker spams this endpoint and grows the heap without bound until OOM (only bounded by `ReadTimeout`, not request count).

**Fix:** sweep expired entries on `Set` (or a janitor goroutine) and add a per-IP rate limit on `/webauthn/login/begin`.

### M-2 — MCP throttle locks out authenticated clients; all tunnel traffic shares one bucket — **live PoC confirmed**

In `handleMCP` (`internal/server/mcp.go:134-144`) the throttle `allow()` runs **before** `mcpAuthorized()`, and `recordSuccess` is unreachable while blocked. Tunneled requests are rebuilt via `http.NewRequestWithContext` with no `RemoteAddr` (`internal/mcptunnel/mcptunnel.go:573-574`), so `clientIPFromRequest` returns `""` → every tunneled request shares the `"<unknown>"` bucket (`login_throttle.go:112-117`).

**Live PoC:** 11 wrong-token `POST /mcp` → `401×11, 429, 429`; the **correct** `MCP_TOKEN` immediately afterwards → **`429`**. One bad request per ≤60 s window sustains the lockout; via the public proxy (which per `docs/MCPProxy.md` relays present-but-wrong tokens) a single attacker can deny MCP service to the legitimate agent indefinitely.

**Fix:** authenticate before throttling (or exempt valid credentials), decay `Failures` when a block expires, and give the tunnel its own bucket.

### M-3 — RSS and Mastodon SSRF guards omit CGNAT `100.64.0.0/10` (Tailscale) and general multicast

Verified side-by-side: the RSS (`pkg/notetype/rss/fetch.go:59-60`) and Mastodon (`pkg/notetype/mastodon/client.go:69-70`) `Dialer.Control` hooks check `IsLoopback || IsPrivate || IsLinkLocalUnicast || IsLinkLocalMulticast || IsUnspecified` — Go's `IsPrivate` does **not** cover `100.64.0.0/10`, and general `IsMulticast()` is missing. The LLM guard (`internal/llm/ssrf.go:57-66`) has both (`IsMulticast()` + `!cgnatNet.Contains(ip)`), so the authors know the range matters; two of three guards lag.

**Exploit:** a remote feed publisher (unauthenticated) sets an item `<link>` to `http://100.64.0.5:3000/…`; the full-content fetch dials it (guard passes), and the response is stored, rendered in the UI, and sent to the LLM — reflective SSRF into tailnet peers. Precondition: the host has a Tailscale/CGNAT interface (common in this app's self-hosted audience). Redirect hops re-dial through the same guard, so a 302 to a CGNAT address works too. Lower-severity siblings: IPv6 transition ranges (6to4/Teredo/NAT64) unblocked in all three guards; guards validate only the proxy hop when `HTTP(S)_PROXY` is set.

**Fix:** one shared guard — call `llm.IsPublicIP` (or add `cgnatNet` + `IsMulticast`) in all three `Control` hooks; set `Proxy: nil` on guarded transports.

### M-4 — Static `INGEST_TOKEN` transits in recorder URLs (`?token=`)

`RecordAudioView.vue:100-102` reads `ingestTokenFromURL(window.location.search)` — "Optional `?token=<ingest token>` lets this page boot without a session (shared recorder link)". The token is the static, non-expiring `INGEST_TOKEN` env secret shared by all ingest routes (the server itself only accepts it via the `Authorization` header — verified `extractBearerToken`, `webauthn.go:306-313` — so the exposure is the URL itself: browser history/sync, proxy and server access logs, copied links). Anyone who obtains a recorder link can inject notes/audio until the env var is rotated. Compounding: there is **no rate limit on ingest-token auth** (`ingest.go:37`, `ingest_web.go:103` — straight 401), so a weak operator-chosen token is online-brute-forceable.

**Fix:** remove the `?token=` flow; mint short-lived, single-purpose recorder tokens per session; strip the query via `history.replaceState` if kept; add the `keyThrottle` to ingest auth failures.

### M-5 — Device-channel identity is claim-based (no proof of possession)

`device.hello` registers whatever `device_id` the client claims (`internal/server/live.go:405-450`, "last connection wins"); `registerSeen` upserts with `ON CONFLICT(device_id) DO UPDATE SET username = excluded.username` (`live_device_queue.go:114-120`) — a cross-user claim **reassigns ownership** of the persisted registry row; the ack guard deletes queue rows scoped by the *claimed* id (`live_device_queue.go:223`). Consequences for anyone holding a session: intercept a victim device's drained queue (ciphertext only — E2E crypto prevents decryption), **destroy** queued messages via early acks, spoof presence, poison the registry (victim's sends get refused). Pairing signatures additionally don't bind `kind`/`request_id`/timestamp and known peers are auto-accepted without prompt, with no revocation/rotation (`frontend/src/device/crypto.js:109-118`, `teleport.js:367-389`, `store.js`) — a stolen old device key keeps access forever and captured `pair.request`s are replayable.

**Severity rationale:** bounded by the E2E layer (no confidentiality loss) and the single-user model (a session holder can already read everything via REST); the real defects are availability/integrity of the device channel and a broken authz model if multi-user ever exists.

**Fix:** proof-of-possession at hello (server nonce + ECDSA over `username|device_id|nonce`, verified against the pub whose fingerprint equals the claimed id — primitives already exist in `crypto.js`); PK on `(username, device_id)`; refuse cross-user claims; sign full pairing frames incl. `request_id` + target challenge; prompt on re-pair; propagate revocation.

---

## Lower-severity findings

**LOW — backend**

- **L-1 Soft-deleted files remain downloadable** via `/file/{noteID}/{fileID}`: `loadFileRecordContext` (`internal/media/service.go:1015`) has no `deleted_at IS NULL` filter and `CanReadFile` never checks `rec.DeletedAt`; bytes stay served until the async delete job drains cache+S3 (forever if it keeps failing). Fix: filter/check `deleted_at`, matching `files.go:223`.
- **L-2 Chunked-upload start has no JSON body cap**: `chunked_upload.go:215` uses `json.NewDecoder(r.Body).Decode` without `http.MaxBytesReader`. **Live PoC contrast:** `POST /notes` with an 8 MB body → `413`; `POST /notes/1/chunked/start` with the same 8 MB body → processed past decode (`503` only because media was unconfigured in the PoC boot). Authenticated memory DoS. Fix: use `s.decodeJSONBody`.
- **L-3 Login CSRF**: `/login` and `/webauthn/login/*` are exempt from origin validation (`security.go:92,150-153`). Nominal impact in a single-user app (attacker needs valid credentials anyway).
- **L-4 Session tokens stored plaintext** in SQLite (`internal/db/auth.go:83-86`); a DB leak replays live tokens for up to 24 h. Fix: store SHA-256(token).
- **L-5 Legacy unsalted SHA-512 password hashes** accepted until the next successful login (`internal/db/password_hash.go:39-43`); DB leak → fast offline cracking. Fix: force rehash at startup.
- **L-6 Login throttle weak points** (`login_throttle.go`): no hard lockout (backoff capped 30 s, ~2-3 guesses/min/IP sustained), 15-min idle resets to 3 free tries; `X-Forwarded-For` never read (spoof-proof, but behind a reverse proxy one attacker can lock out the owner); unknown usernames skip Argon2 → timing-based username enumeration.
- **L-7 MCP error messages are a metadata oracle** (`mcp.go:351-355,385,594-598`): distinct "not found" / "of type %q" / "marked highly private" responses let any MCP credential holder map every note's existence, type, and privacy flag. Deliberate per comment, but disclosed to external agents. Fix: uniform "not found".
- **L-8 `GET /ingest/token` lacks `Cache-Control: no-store`** — **live PoC confirmed** (response headers: `200`, `Content-Type: application/json`, no Cache-Control); `/ingest/` is missing from `isSensitivePath` (`auth.go:181-203`). The long-lived bearer secret is cacheable. Fix: set `no-store`; add `/ingest/` to `isSensitivePath`.
- **L-9 Mastodon OAuth `redirect_base` is client-supplied** (`pkg/notetype/mastodon/oauth.go:56-69,144-151`): an authenticated session can register an attacker origin as the bounce URL so the auth code is delivered there; mitigated by 256-bit state + server-stored client secret + single-user. Also the state-TTL check fails open on unparseable `created_at` (`oauth.go:223-224`). Fix: derive redirect base from server config only; fail closed on parse errors.
- **L-10 Media cache filename built from an unvalidated DB column** (`internal/media/cache.go:16-17`): a malicious *restored* DB can store `../../…` in `ciphertext_sha256` and escape the cache root on read/delete. Precondition: hostile backup restore. Fix: enforce `^[0-9a-f]{64}$`.
- **L-11 Backup/restore hardening** (all require a key-holder or bucket write access — defense in depth): legacy MEB1 **v1** streams accepted at EOF with no chunk-count marker → truncation of legacy `.db.enc` objects restores "successfully" with the tail silently gone (`internal/backup/crypto.go:341-352`; v2 is immune); restore uploads media to S3 **before** DB `integrity_check`/atomic install (`bundle.go:428` vs `:468`); bundle parser accepts duplicate `manifest.json`, skips verification on empty expected hash, and never checks tar `Typeflag` (`bundle.go:380,452-456,575`); retention `newestKey` computed over unparseable foreign keys → purge permanently skipped (`backup.go:240-248`); legacy restore path buffers whole objects in RAM (`crypto.go:272`).
- **L-12 Teleport reassembly trusts peer-controlled `size`/`total`/`seq`** (`frontend/src/device/teleport.js:616-644`): a malicious paired peer can OOM the tab or silently corrupt reassembly. Fix: cap/validate and verify Σchunk lengths == size.
- **L-13 `recipe_overview` `thumbnail_url` bound to `<img :src>` with no scheme check** (`pkg/notetype/recipeoverview/recipeoverview.go:133-147` → `RecipeOverviewNoteType.vue:94`): tracking-pixel loads from recipe bodies; breaks the safeHref discipline used everywhere else. Not script-executable.

**LOW — frontend / extension**

- **L-14 Device ECDH private key stored as extractable JWK in `localStorage`** (`frontend/src/device/store.js:46-49`): any XSS or malicious extension → permanent device impersonation + teleport decryption, surviving logout. Fix: non-extractable `CryptoKey` in IndexedDB.
- **L-15 CSP `connect-src 'self' ws: wss:`** (`internal/server/security.go:14`) allows WebSocket exfiltration to **any** host — a ready-made exfil channel for any future XSS. Fix: host-scope or drop (same-origin ws is covered by `'self'`).
- **L-16 WebSocket upgrader `CheckOrigin` returns `true`** (`internal/server/live.go:167-169`). **Verified mitigated**: `handleWebSocket` re-validates Origin against the trusted allowlist when present — live PoC: evil origin + valid session cookie → `403`, trusted origin → `101` (upgrade). Keep as defense-in-depth fix (wire `CheckOrigin` to `validateTrustedOrigin`).
- **L-17 Browser extension**: password-field text can be clipped into a note (`browser-extension/src/content.js:184-190` — no `type === "password"` check); bearer token sent in cleartext when the server URL is `http://` (`shared.js:92`, `background.js:84-87`; README even suggests a LAN `http://` URL); over-broad `host_permissions: <all http(s)>` + `all_frames` content scripts (info; no exploit path found — every capture is user-gestured, no `externally_connectable`, no page-reachable message channel).
- **L-18 First-run admin password and auto-generated MCP tunnel token are printed to stdout** (`auth.go:74`, `server.go:322-346`) — persists in journald/log files.

**INFO — architectural**

- **Single-user invariant everywhere**: `notes`/`files`/`jobs` have no owner column and no handler scopes by username; safe only while the `auth` table stays single-user (no user-management endpoint exists today). One extra user row = every user reads everything; the live hub also broadcasts `notes.changed` to all connections regardless of username. Document the invariant or add owner scoping before multi-user.
- **Plaintext secrets in the DB by design**: session tokens, media per-file AES keys/nonces, and the MCP tunnel token all live in SQLite (and therefore in every encrypted backup) — media encryption protects S3 objects at rest only, not against DB-file disclosure.
- **Exported guard-bypass seams**: `llm.AllowPrivateHosts` (exported var) and `mastodon.SetAllowPrivateHostsForTest` (exported func) — no production callers found (verified by grep); unexport to prevent future accidental process-wide guard disabling.
- **PDF parser** (`ledongthuc/pdf` via `internal/media/text.go`): output is capped (1 MiB / 10 000 pages) but library-internal allocations from a malicious xref/stream inside a 64 MiB upload are unbounded — unquantified DoS potential.
- **Ingested content can egress before the user sets `high_private`** (title/auto-tag jobs fire on create) — subsumed by H-3's fix.

---

## Dependency scan

- **`govulncheck ./...` (Go):** **0 reachable vulnerabilities.** Two module-level advisories in `golang.org/x/net@v0.63.0` not reached by this code — GO-2026-7052 (ReverseProxy trailer CPU) and GO-2026-7051 (IDNA processing CPU in net/http), both fixed in **v0.64.0** → recommend `go get golang.org/x/net@v0.64.0` (pulls x/crypto v0.60.0). `gorilla/websocket` is pinned at the pseudo-version containing the mask-key crypto/rand fix (commit `d67f4185`). No known CVEs for `go-webauthn@v0.18.2`.
- **`npm audit` (frontend):** 1 moderate — `minimatch` ReDoS (GHSA-p9q2-3w37-w9wr) in the **dev-only** dependency chain; `npm audit fix`. Installed `markdown-it` is **14.3.3** (lockfile), which is past CVE-2026-2327 and CVE-2026-111758 — not vulnerable. `dompurify@3.5.1` is present in the lockfile but **not imported anywhere** (the `overrides` entry is inert); XSS defense currently rests entirely on `markdown-it html:false` + `validateLink` — consider actually wiring DOMPurify as defense in depth.

---

## Areas reviewed and found clean (no findings)

- **SQL injection:** every request-reachable query across server, db, jobs, tags, searchindex, media, backup, and all plugins is parameterized; dynamic identifiers are constants or allowlisted (`search.go` table/column maps, FTS token stripping, constant IN-lists). `inferencerNotesWhere` has exactly one caller, passing the constant `"1=1"` (verified).
- **Command injection:** the only `os/exec` use is `ffprobe`/`ffmpeg` via argv arrays on server-generated temp paths (`internal/media/sttchunk.go`) — no shell, no user-controlled args.
- **Path traversal:** SPA handler contained via `filepath.Clean`+`Join` (`static.go:24`); chunked-upload filesystem paths gated on DB lookup of server-generated UUIDs; tar restore never maps entry names to local paths (spools to `CreateTemp`); S3/cache keys are date+SHA256 / int-hex.
- **Stored XSS:** full chain verified — MIME sniffed from content, never client-claimed (`service.go:158`); inline whitelist excludes HTML/SVG/XML (`mime.go`); everything else gets `Content-Disposition: attachment` + `CSP default-src 'none'` + `nosniff` (`file_policy.go`); markdown rendered with `html:false` + default `validateLink` (blocks `javascript:`/`data:`/`vbscript:`); spoiler titles escaped; `ArchiveChatModal.renderAnswer` escapes `&<>` before templating; RSS/Mastodon URLs double-gated by server `safeURL` + client `safeHref`; all other dynamic text via Vue `{{ }}`; no `innerHTML`/`eval`/`new Function` anywhere in `frontend/src`; no cross-origin `postMessage` handlers.
- **CSRF/session:** origin allowlist derived from config `public_base_url` only (never from the Host header); host-only SameSite=Lax HttpOnly cookie; cookie-authed state-changing requests fail closed without a trusted Origin/Referer; 256-bit crypto-rand session tokens with 24 h expiry and server-side logout; login throttling present; Argon2id (64 MiB, t=3, p=2) for current hashes.
- **WebAuthn:** RP ID/origins config-derived and library-validated; register routes behind session auth; `wa_sid` cookie HttpOnly+SameSite=Strict, single-use store entries; IP-literal RP IDs degrade to passkeys-disabled instead of crashing.
- **MCP/tunnel:** constant-time token compare; JSON-RPC batches rejected, 1 MiB body cap, fixed method switch; tunnel frames size-capped, method/path-allowlisted, re-entering the real `handleMCP` auth (a malicious proxy cannot bypass auth); tunnel token 32-byte random, persisted, never derived from `MCP_TOKEN`; the `high_private` wall on all five task tools verified (filter baked into the shared select + explicit re-checks; `add_todo` cannot set type/parent/privacy).
- **Ingest endpoints:** constant-time token compare; MIME-sniff allowlist before side effects; `/ingest/web` forces `Type: "standard"`, normalizes URL (http(s), no creds/control chars/angle brackets) and caps title/content; parent FK enforced in-transaction.
- **Backup crypto (v2):** per-chunk nonces derived bijectively from a random base (no reuse); reordering/truncation/trailing-data/downgrade all rejected; final marker binds chunk count via domain-separated AAD; restore runs `PRAGMA integrity_check` before atomic same-dir rename; replica downloads SHA-256-verified before decrypt.
- **OAuth (Mastodon):** 256-bit random single-use state with 10-min TTL; callback behind session auth; completion/error pages `html.EscapeString` all interpolated values.
- **Job system:** enqueue requires a registered `(plugin_id, name)`; no HTTP endpoint enqueues arbitrary job names/payloads; retry/cancel parameterized.
- **Security headers:** CSP (+per-request nonce for SPA inline scripts), `nosniff`, frame-deny, HSTS when Secure, `no-store` on sensitive paths, CORP same-origin on files; no CORS headers emitted; no pprof/debug routes.

---

## Prioritized recommendations

1. **Remove `device_path` from `print_recipe`** (H-1) — one-line fix, removes an arbitrary-file-overwrite primitive. Add a regression test that the action rejects non-device paths.
2. **Rotate and relocate the working-tree secrets** (H-2): new `BACKUP_ENCRYPTION_KEY`, both S3 keypairs, `INGEST_TOKEN` (use a high-entropy random value); `chmod 600`; keep `mentis.db` out of the source tree.
3. **Enforce `high_private` on all LLM egress paths** (H-3) or narrow the documented guarantee; add `high_private = 0` filters to the bulk tasks.
4. **Fix the two DoS primitives** (M-1 WebAuthn store eviction + rate limit; M-2 auth-before-throttle on `/mcp`).
5. **Unify the three SSRF guards** on `llm.IsPublicIP` (M-3) — closes the Tailscale/CGNAT gap.
6. **Remove the `?token=` recorder flow** (M-4) and add throttling to ingest auth.
7. **Add proof-of-possession to `device.hello`** and bind pairing signatures to `request_id` + challenge (M-5).
8. Sweep the LOW items: `deleted_at` filter on file serving, `decodeJSONBody` for chunked start, `no-store` on `/ingest/token`, plaintext session-token hashing, legacy SHA-512 forced rehash, uniform MCP errors, `connect-src` host-scoping, `CheckOrigin` wiring, x/net v0.64.0 upgrade, `npm audit fix`.

*Residual risk note:* the single-user design means most "authenticated" findings require the owner's session or a stolen 24 h token; the highest-value targets for an external attacker remain the unauthenticated surfaces (`/login`, `/webauthn/login/begin`, `/mcp`, `/ingest/*`, `/ws`) — of which the WebAuthn store growth (M-1), login-throttle lockout (M-6), Argon2 amplification (M-8), and MCP throttle poisoning (M-2, via the public tunnel) are directly exploitable today.

---

## Round-2 addendum — deep verification with live PoCs (2026-12-30, later same day)

**Method:** second wave of 4 read-only deep-dives on previously unread files (server internals, LLM/RSS pipeline, frontend workers/service worker, deployment/CI), plus live end-to-end PoCs against a throwaway local instance (temp DB, a mock LLM backend logging every request body, headless Chromium). All PoC infrastructure was destroyed afterwards; the repo tree was left clean (only this report was added).

### A. Live PoC results (new evidence)

**A.1 — H-1 escalated: arbitrary file write → same-origin stored XSS, executed in a real browser.**
Chain reproduced end-to-end: (1) create a recipe note whose body carries a wrap-safe `<script>` payload; (2) `POST /notes/{id}/actions/print_recipe {"params":{"device_path":".../FrontEndDist/index.html"}}` → `{"printed":true}`, file overwritten from offset 0; (3) `GET /` → the SPA handler reads the poisoned file, `applyInlineScriptNonce` (`internal/server/static.go:52-77`) mints a CSP nonce for the planted inline `<script>` and adds `'nonce-…'` to the response CSP; (4) headless Chromium loads the page and **executes the injected script**: `RESULT {"documentTitle":"XSS-PWNED-9b2","injectedDivPresent":true}`.
Notes: the receipt formatter word-wraps at 48 columns (`pkg/notetype/recipe/print.go:15`), so payloads need short space-separated tokens — a first attempt failed because the wrap split a JS string literal; a second failed because it split `</script>` itself, which also makes the nonce regex span the later module tag (containing `src=`) and skip nonce injection (fail-closed, but shows the injector operates on multi-tag regex matches). Impact: a stolen 24 h token (or any session) plants a persistent same-origin script that survives logout and token rotation, rides the HttpOnly cookie for API calls, and can read the device private key from localStorage and the ingest token from `GET /ingest/token`.

**A.2 — H-3 reproduced live: a high_private body reached the configured LLM backend.**
Booted with `[llm] base_url` pointing at a logging mock (standing in for any remote OpenAI-compatible provider — config.toml clients are deliberately unguarded). Created a note with `"high_private": true` (response confirmed the flag). Within seconds the marker string arrived at the mock **4 times: 3× `POST /v1/chat/completions` (title generation, auto-tags) and 1× `POST /v1/embeddings` (vss_index)**. `GET /jobs` simultaneously exposed the full private body inside the `generate_title` run's `payload`. Round-2 code verification added three aggravating facts: archive chat keys "remote" on the routing **label** (`internal/server/chat.go:140` `remote := res.Source == SourceNote`) — `SourceConfig` is assumed local although config.toml tiers can be remote — and on any `ResolveChat` error chat **fails open** to the config client with forced `SourceConfig` (chat.go:134-139), including private notes in the outgoing context; RSS **summarize** resolves via plain `ResolveChat` with no note IDs while classify uses `ResolveChatForNotes` (`pkg/notetype/rss/summarize.go:119` vs `classify.go:294`) — a high_private reader's articles are still summarized remotely; and `ResolveChatForNotes` itself passes through any non-`SourceNote` resolution unchecked and downgrades to the config client (`pkg/notetype/llminferencer/privacy.go:90-103`) — the "safe" fallback can be remote.

**A.3 — M-5 exploited end-to-end, including cross-user takeover.**
A Go WS client drove the real server: (1) admin queued a teleport message to offline `victim-dev` (`status="queued" queue_id=1`); (2) an attacker connection sent `device.hello` claiming `victim-dev` with **no proof of possession** and received the drained frame (`data="CIPHERTEXT-BLOB-ABC" queue_id=1 from="sender-dev"`); (3) the attacker's `device.ack` destroyed the row — the real victim reconnected to an **empty queue**; (4) a second user (created by inserting one row with a legacy SHA-512 hash — itself proving the legacy login path) claimed the same device id: the persisted registry row was **reassigned cross-user** (`ON CONFLICT DO UPDATE SET username=`), admin's next send was **`refused`**, and user2's connection holding the id received messages — full identity control transferred. E2E encryption still prevents decryption of teleport payloads; the proven impact is queue destruction, presence spoofing, lockout, and registry poisoning.

**A.4 — M-1 quantified white-box + live.** Live: unauthenticated `GET /webauthn/login/begin` returns 200 + a fresh `wa_sid` cookie per request. White-box (temporary in-package test, deleted afterwards): 200,000 `Set()` calls → **200,000 entries retained, +81.0 MiB heap (424 bytes/entry), zero evictions**. At ~424 B/entry, ~10M requests ≈ 4 GB → OOM; the endpoint is public and unthrottled.

**A.5 — M-6 NEW: login throttle locks out the legitimate user — reproduced live.** 4 wrong-password attempts for `admin` → the **correct** password immediately after gets **429**; after the block window expires it gets 200. The throttle is keyed on the username and `allow()` runs before password verification (`internal/server/auth.go:107-125`), so anyone who knows the username can deny the owner login in rolling ≤30 s windows, sustained with ~1 request per window. Unauthenticated availability attack on the only account.

**A.6 — Path-confusion probes: clean.** 12 encoded/traversal probes (`curl --path-as-is`): Go 1.27 ServeMux redirects (307) or rejects (400) `..`/encoded segments; the SPA fallback answers 200 with index.html but **zero canary leakage** — `/..%2fsecret.txt`, `/%2e%2e/secret.txt`, `/assets/..%2f..%2fsecret.txt` etc. never escaped `FrontEndDist`. Closes the round-1 "suspected" item.

**A.7 — SSRF guard semantics proven with Go's own `net.IP`:** `100.64.0.1` and `100.115.92.3` (CGNAT/Tailscale) → RSS/Mastodon guard **allows**, LLM guard blocks; `2002::1` (6to4) and `64:ff9b::7f00:1` (NAT64 embedding 127.0.0.1) → **both allow**. Confirms M-3 and the IPv6-transition-range gap.

**A.8 — MCP metadata oracle reproduced live:** `get_todo` on a high_private note → *"task note 1 is marked highly private and cannot be accessed via MCP"*; on a task note → full JSON; on a nonexistent id → not-found. Existence + type + privacy flag disclosed to any MCP credential holder (L-7).

**A.9 — `/system/*` disclosure:** `/system/stats` returns counts only (clean); `/system/ai-status` returns **all LLM base URLs + models + tiers** (internal-infrastructure recon for any session holder); `/system/printer-status` returns probed device paths. Info/low (single-user).

### B. New findings from round 2 (code-verified unless noted)

- **B.1 HIGH — tracked `scripts/test_search.py` resets the admin password to a committed value in the production DB.** `scripts/test_search.py:176-206` (`ensure_admin_password(db_path, password="testpass123")`) executes `UPDATE auth SET password_hash = <sha512("testpass123")> WHERE username='admin'`; `main()` calls it unconditionally (`:713`) with `--db` defaulting to **`mentis.db`** (`:707`) — the production DB in the repo root. The server accepts any 128-hex-char legacy SHA-512 hash (`internal/db/password_hash.go:109-118`) — the exact path exploited in A.3 to mint a second user. Anyone running the repo's own test script against the default path silently replaces the admin credential with a publicly-committed string and destroys the original. Not referenced in README, but tracked and runnable. Fix: delete the function / run against throwaway DBs; remove legacy SHA-512 acceptance.
- **B.2 MEDIUM — service worker caches any same-origin GET navigation response as the app shell, ignoring `no-store`.** `frontend/public/sw.js:36-47`: the navigate branch does `cache.put("/index.html", response.clone())` unconditionally — no `response.ok`, no Content-Type check, and the Cache API ignores HTTP cache headers. `API_PREFIX` (sw.js:4) omits `/session`, `/oauth`, `/ingest`, `/system`, `/devices`, `/mcp`, `/ws`. Natural trigger: the Mastodon OAuth redirect tab lands on `/oauth/mastodon/callback`, whose completion page ("Logged in as @account") the server explicitly marks `no-store` (`internal/server/auth.go:160-166`) — yet it is persisted in Cache Storage, survives logout, and is served as the offline shell for every navigation. A manual top-level navigation to `GET /ingest/token` would persist the ingest bearer token the same way. Fix: cache only `response.ok` + `text/html` on known SPA routes; extend API_PREFIX; skip `no-store` responses.
- **B.3 MEDIUM — unauthenticated Argon2 memory/CPU amplification on `/login`.** Each password verification allocates **64 MiB** (`internal/db/password_hash.go:15-22`: m=64*1024 KiB, t=3, p=2). `handleLogin` checks the throttle (`allow()`) and records failures only *after* the Argon2 verify, so N concurrent `POST /login` requests all pass the check before any failure is recorded → N×64 MiB + N×3 Argon2 passes, with no concurrency cap in the HTTP server (~100 concurrent connections ≈ 6.4 GB). Fix: bound concurrent verifications (semaphore); dummy-hash unknown users.
- **B.4 MEDIUM — default container deployment serves plaintext HTTP on all interfaces with non-Secure cookies, no Host enforcement, and root.** `compose.yaml:9` publishes `"${MENTIS_HTTP_PORT:-8080}:8080"` (binds 0.0.0.0); `config.container.toml` sets `addr = ":8080"` and no `public_base_url` → derived `http://localhost:8080` → `CookieSecure=false`, `EnforceTrustedHost=false` (`internal/server/config.go:52-54,69,102`); the https-refusal at config.go:71 only fires when `public_base_url` is explicitly set. Out-of-the-box `docker compose up` exposes login/session/cookies to LAN sniffing. The Dockerfile also has no `USER` directive (runs as root). Fix: bind 127.0.0.1 by default; refuse unspecified listen addrs without explicit `public_base_url`; add a non-root USER.
- **B.5 MEDIUM — supply chain: unpinned prebuilt `lib/vec0.so` loaded in-process.** `internal/db/db.go:49-58` loads the committed native blob with full process privileges; no sha256 pin exists in code, CI, or docs (grep-verified); `.gitignore` `/lib/*` + negations hides any other file dropped into `lib/`; CI bakes it into the published image. Anyone with commit access swapping the blob gets native code execution in every build. Fix: pin sha256 in CI and verify before load, or build from the pinned upstream commit.
- **B.6 LOW — chunked-upload body limits installed too late (extends L-2).** `internal/server/chunked_upload.go:455` calls `r.FormValue("index")` **before** `limitUploadBody` (`:493`); `FormValue` triggers `ParseForm`/`ParseMultipartForm`, consuming the entire body (RAM for urlencoded, unbounded temp-disk spill for multipart) — the comment at :452-454 claiming otherwise is wrong, and the MaxBytesReader at :493 then governs nothing. Authenticated multi-GB body → RAM/disk exhaustion.
- **B.7 LOW — state-changing GET exempt from origin enforcement.** `handleChunkedStatus` (`chunked_upload.go:557-581`) is a GET that can call `retryFinishedChunkedUpload` → DB writes, `os.RemoveAll(chunksDir)`, note-revision INSERT, WS broadcast. All GETs skip origin checks (`security.go:88`); with the SameSite=Lax cookie a cross-site top-level navigation can trigger it (needs noteID + uploadID UUID; mostly idempotent). Fix: move retry to POST.
- **B.8 LOW — unbounded device-registry state (extends M-5).** `device.hello` accepts any non-empty id up to the 4 MiB WS limit; every id persists a `device_registry` row forever (no TTL; `sweepExpired` touches only `device_queue`) and inserts a `drainLocks` map entry that is **never deleted** (`internal/server/live.go:560-563`) — authenticated memory/DB growth + presence-broadcast spam.
- **B.9 LOW — unbounded LLM-response memory on hostile backends (verified).** `internal/llm/stream.go:207` `ReadString(0)` unbounded on non-200; `answer`/`thinking` `strings.Builder`s grow uncapped (`:211-213`); `internal/llm/ollama.go:370` `io.ReadAll` on error paths and `:377` unbounded `json.Decoder` on success. A malicious/compromised provider (or MITM — note-sourced URLs allow plain http) streams endless data → OOM. Fix: apply the existing `readLimitedMediaResponse` pattern everywhere; cap streamed totals.
- **B.10 LOW — fail-open resolver errors (extends H-3).** `classify.go:295-296` falls back to the config client on **any** `ResolveChatForNotes` error — including the `AnyNoteHighPrivate` DB error — sending the prompt-note body anyway (realistic under SQLite lock contention). Chat does the same (A.2).
- **B.11 LOW — STT chunked transcription iterates container-declared duration with no chunk-count cap.** `internal/media/stt.go:246-251` `for i := 0; ; i++` bounded only by `sttChunkWindowAt(dur, i)`; `parseSTTDuration` rejects NaN/Inf/negative but not huge values → a crafted audio file claiming a huge duration drives unbounded ffmpeg cuts + STT LLM calls (authenticated cost DoS). Memory is lazily bounded (one window at a time); the request count is not.
- **B.12 LOW — Mistral batch apply trusts provider-controlled `custom_id` without note scoping.** `pkg/notetype/rss/batch.go:430,459` parses `custom_id` as an item id; `storeClassificationGuarded` (`pkg/notetype/rss/classify.go:475-482`) updates `ct_rss_items … WHERE id = ?` with **no note_id scoping** — a malicious/compromised provider can write classification results into other readers' items.
- **B.13 LOW — unbounded FTS candidate scans in search.** `internal/server/search.go:688,751,772,844` run `MATCH ?` with no LIMIT and score all candidates in memory; a single-character query scans a large fraction of the DB (authenticated DoS on large archives).
- **B.14 LOW — deployment/repo hygiene (all verified):** `.dockerignore` does not exclude `.env`, `start.sh`, `config.toml`, or `mentis-data/` (which holds a second live DB + media cache) → they travel in the `docker build` context to the daemon (targeted COPYs keep them out of the image today); the operator's real Tailscale IP `100.111.10.89` is committed in tracked tests (`internal/llm/ssrf_test.go:32`, `pkg/notetype/llminferencer/llminferencer_test.go:987`); `config.toml` sets `tls_insecure = true` (disables cert validation for the backend that processes all note content); the MCP tunnel token is printed in clear to stdout (`server.go:353`) contrary to `docs/MCPProxy.md` §4, and `mcptunnel.Config.Validate()` (`mcptunnel.go:98-123`) does not reject userinfo/query in `proxy_url` (a URL-embedded token would leak to logs and `/system/stats`); `chronos.py` (a commit-date falsification tool) and `.git/filter-repo/` artifacts are present — commit timestamps in this repo are not forensically trustworthy; `.env` contains a large dead legacy block nothing reads (credential sprawl; two S3 keypairs across `.env`/`start.sh`).
- **B.15 INFO — tunnel goroutine growth (suspected, unverified):** on the 115 s timeout the handler goroutine is abandoned best-effort (`mcptunnel.go:501-535`); a flooding malicious proxy could grow goroutines if the `/mcp` chain ever ignores ctx.
- **B.16 LOW — teleport reassembly, extended (r2frontend):** beyond trusting peer-declared `size`/`total`/`seq` (L-12), the 20-min stale-transfer sweep only runs while the teleport modal is mounted — if the modal is never opened, the `transfers` map grows all session with no eviction. Fix: allocate from received byte count; bound `total`/`seq`/`size`/`data`; sweep unconditionally; key dedup by `(peer, transfer_id)`.

### C. Updated prioritized recommendations (supersedes and extends round 1)

1. **Remove `device_path` from `print_recipe`** (H-1) — now proven to chain into stored XSS with real browser execution; also make the SPA nonce injector operate per-tag, not on multi-tag regex spans.
2. **Delete `ensure_admin_password` from `scripts/test_search.py` and remove legacy SHA-512 acceptance** (B.1) — together they are a credential-reset hazard; rotate the admin password if the script was ever run against the production DB.
3. **Rotate/relocate working-tree secrets** (H-2); add `.env`, `start.sh`, `mentis-data/` to `.dockerignore`; strip the real Tailscale IP from tracked tests.
4. **Enforce `high_private` by destination, not routing label** (H-3/A.2): treat non-loopback resolved base URLs as remote everywhere (chat, title, tags, subtasks, embeddings, OCR/STT, RSS summarize), fail closed on resolver/privacy-check errors, and stop persisting full note bodies in job payloads.
5. **Fix the unauthenticated DoS set:** WebAuthn store eviction + rate limit (A.4); login-throttle redesign (A.5 — verify-then-throttle or per-IP-only, and warn the owner on lockout); Argon2 concurrency semaphore (B.3); MCP auth-before-throttle (M-2).
6. **Device channel:** proof-of-possession at hello, PK `(username, device_id)`, refuse cross-user claims, TTL the registry, evict `drainLocks`, bound id length (A.3/B.8).
7. **SSRF:** unify all guards on `llm.IsPublicIP` incl. CGNAT/multicast/IPv6-transition ranges (A.7); require https for non-loopback note-sourced provider URLs.
8. **Service worker:** restrict caching to ok `text/html` SPA routes, extend `API_PREFIX`, honor `no-store` (B.2); scrub the recorder `?token=` from the URL after boot (M-4).
9. **Container/deployment:** bind 127.0.0.1 by default, require explicit `public_base_url` for unspecified addrs, add a non-root USER, pin the vec0.so sha256 (B.4/B.5).
10. **Bound everything unbounded:** chunked-upload body caps before any `FormValue`/`Decode` (B.6), LLM response readers (B.9), FTS candidate LIMITs (B.13), STT chunk-count cap (B.11), device registry (B.8), teleport reassembly fields + unconditional sweep (B.16).
