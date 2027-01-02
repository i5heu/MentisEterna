# MentisEterna — Agent Guide

Personal note-taking app with vector search. Go backend + Vue 3 frontend, SQLite + VSS extensions, LocalAI embeddings.

## Architecture

```
cmd/server/      — main binary (Go HTTP server)
cmd/backfill/    — one-shot tool: generate missing embeddings for existing notes
cmd/restore/     — one-shot tool: download + decrypt a backup from S3
internal/backup/ — AES-256-GCM encrypted database backups to S3
internal/db/     — SQLite wrapper + migration orchestration (db.go), domain migrations
                 (migrate_auth/jobs/notes/media/tags/fts/vector.go), auth, session management
internal/llm/    — LocalAI embedding/chat clients; legacy interfaces plus optional
                 context-aware cancellation helpers (context.go)
internal/media/ — encrypted file storage lifecycle (service.go), replica repair (repair.go),
                 deletion/inline/unknown-S3 maintenance (maintenance.go), OCR/STT
internal/mcp/    — MCP JSON-RPC protocol core (transport-agnostic)
internal/mcptunnel/ — outbound MCP proxy tunnel client (see docs/MCPProxy.md)
internal/server/ — HTTP handlers, WebAuthn, SPA static serving
                 (file map: notes.go = note models + CRUD handlers ·
                 notes_actions.go = plugin action dispatch · notes_tags.go = tag
                 persistence + tag/auto-tag endpoints · notes_uploads.go = inline-upload
                 placeholder resolution · notes_attachments.go = attachment metadata/MIME
                 helpers · note_types.go = note-type catalog · tasks.go = job-task
                 bridge (VSS/title/backup/OCR/STT/auto-tag tasks + enqueue helpers) ·
                 admin.go = backup/reindex/printer/AI-status/system-stats endpoints ·
                 jobs_api.go = /jobs API · respond.go = writeJSON/writeErr/requireMethod)
pkg/notetype/    — Note type plugin interface, registry, test harness, and built-in plugins
frontend/        — Vue 3 + Vite app (dev proxy → :8080)
frontend/src/note-types/ — Vue components per note type + shared registry
frontend/src/device/ — E2E device channel: crypto, identity store, pairing, teleport
browser-extension/ — dependency-free Chrome/Firefox MV3 web clipper (selection/readable-page
                 capture → POST /ingest/web; see browser-extension/README.md)
FrontEndDist/    — Vite build output (served by Go server at runtime)
lib/             — Pre-built SQLite extension: vec0.so, committed to the repo
                 (sqlite-vec, MIT OR Apache-2.0; see lib/vec0.LICENSE; do NOT regenerate)
```

Notes store content history in `updates` table (body was migrated out of `notes`). Vector table `vss_notes` holds 2560-dim embeddings indexed by `rowid = notes.id`.

## Creating Custom Note Types

Note types are plugin-based. Each type is a Go package in `pkg/notetype/<name>/` that implements the `Plugin` interface defined in `pkg/notetype/notetype.go`. Plugins self-register via `init()` and are auto-discovered by the server at startup.

### The Plugin interface (required)

Every note type must implement the `Plugin` base interface:

- `ID() string` — unique short name (e.g. `"yourtype"`)
- `InitSchema(db *sql.DB) error` — create `ct_yourtype_*` tables with `FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE`
- `Manifest() Manifest` — static type metadata (label, icon, category, editor/viewer modes, actions, capabilities, `Singleton` = only one note of this type per app; the server enforces it on create and type changes and the frontend hides the type from pickers once taken)
- `CronJobs() []CronJob` — background tasks (or return nil)

### Optional capability interfaces

Plugins may also implement these optional interfaces as needed:

- `ConfigValidator` — `ValidateConfig(json.RawMessage) error` — validate the persisted config payload
- `ConfigSaver` — `SaveConfig(ctx, tx, userID, noteID, config) error` — persist config in a transaction
- `ConfigLoader` — `LoadConfig(ctx, db, userID, noteID) (json.RawMessage, error)` — load persisted config
- `ViewBuilder` — `BuildView(ctx, db, userID, noteID) (any, error)` — build computed/derived view data
- `ActionHandler` — `HandleAction(ctx, db, userID, noteID, actionID, params) (any, error)` — execute actions
- `JobEnqueuer` — `SetJobEnqueueFunc(fn func(pluginID, jobName string, payload []byte) (int64, error))` — lets a plugin's actions enqueue background jobs; the server injects the job manager's `Enqueue`
- `ProgressReporter` — `SetProgressFunc(fn func(payload json.RawMessage))` — lets a plugin stream live progress for long-running background work; the server injects a broadcast that relays the payload to all ws connections as a `plugin.progress` live message (`{plugin_id, data}`). Implemented by `rss` (evaluation drain: `{note_id, done, total, finished}` per article)
- `CallStatsRecorder` — `SetCallStatsDB(db *sql.DB)` + `RecordCall(stats llm.CallStats)` — the app's LLM call ledger: the server injects the db at startup and attaches `RecordCall` to directly constructed clients through `llm.CallStatsRecorderSetter`; resolved clients carry an explicitly owned DB-backed recorder (tokens, routing, latency). `RecordCall` must be concurrency-safe, non-blocking, error-swallowing, and never panic. Implemented by `llminferencer`

**Capability declaration is mandatory**: if a plugin's `Manifest` declares `HasConfig=true`, the plugin MUST implement `ConfigValidator`, `ConfigSaver`, and `ConfigLoader`. Similarly for `HasView` (→ `ViewBuilder`) and `HasActions` (→ `ActionHandler`). The server validates this at startup and will `log.Fatal` on mismatch.

The server populates `plugin.config` and `plugin.view` on note detail responses from `ConfigLoader` and `ViewBuilder`. Actions are declared in the manifest and dispatched through `ActionHandler`.

### API routes

- `GET /note-types` — catalog of all available note types (includes synthetic `standard` type)
- `GET /notes/:id` — note detail with `plugin.config` and `plugin.view`
- Note create/update validate `type` against the plugin registry (+ synthetic `standard`) and map a non-existent `parent_id` to 400, not 500 (§3.24); tag names are capped at 100 runes in `tags.NormalizeName` (M-13), the choke point for manual, auto-tag, and MCP writes; search queries are capped (500 runes / 24 FTS terms / 500 candidates per FTS scan, M-12)
- `PUT /notes/:id` uses presence semantics: an omitted field preserves its current value, an explicit `null` clears it (`parent_id` detaches, `tags` clears, blank `title` → "Untitled", blank `type` → "standard"); a body revision is appended only when the body is present AND changed (audit: partial sends used to silently detach notes). The note history endpoint returns at most 200 revisions (`?limit=` bounded by that cap) and flags truncation via the `X-Note-History-Truncated: true` response header
- `POST /account/password` (session-authenticated) rotates the admin password: `{current_password, new_password}` (min 12 chars), deletes all other sessions and closes their websockets
- Plugin action dispatch enforces the manifest: an `actionID` not declared in the plugin's `Manifest().Actions` is refused with 404 before reaching the handler (audit: the manifest was advisory)
- `POST /notes/:id/privacy` — toggle the `high_private` flag (remote LLM providers never read the note)
- `GET /notes/:id/related` — semantic neighbor notes (vector search, excludes self/ancestors/children)
- `POST /notes/chat` — archive chat (RAG): answers questions over your notes, NDJSON stream (see "Archive Chat & Related Notes")
- `POST /notes/:id/actions/:actionID` — execute a plugin action
- `POST /notes/:id/action` — legacy action route (delegates to same dispatcher)
- `POST /ingest/web` — INGEST_TOKEN-authenticated browser clipper: create a standard note from title/source URL/plain-text content (+ optional parent/tags); the server never fetches the URL
- `POST /mcp` — MCP (Model Context Protocol) endpoint, streamable-http transport (see "MCP Endpoint")

## LLM Inferencer Note & Usage Resolution

Remote LLM inference (OpenRouter, Mistral, any OpenAI-compatible endpoint) is
configured in the app's **single** `llm_inferencer` note — the note type is a
**singleton** (manifest `Singleton: true`): the server rejects creating or
switching to a second one with a 400 (`singletonCheck` in notes.go), and the
frontend type picker hides the type once an instance exists. The note
carries: provider + base URL + a **write-only API key** (stored in
`ct_llm_inferencer_config.api_key`, never returned by LoadConfig — empty on
save keeps it, `clear_api_key` removes it) + four tier models
(**big/middle/small/tiny**) + `usages` mappings (`{tier}`, direct `{model}`,
or `{local: true}` = explicit pin to the config.toml local LLM, which beats
`default_tier`) + optional `default_tier`.

The usage catalog (`internal/llm/usage.go`) lists the app's LLM usages
(chat, rss_classify, rss_summarize, title, tags, subtasks) with a `Wired`
flag.
Wired usages resolve per call site via `llminferencer.ResolveChat(db, usage)`
— no anchor: the singleton note applies globally from anywhere in the tree.
It binds usages that map to a tier/model of its provider; `{local: true}`
pins and unmapped usages resolve to the `config.toml` feature/tier client
(`Source: "local"` / `"config"`). The view surfaces the per-usage
config.toml defaults (`llm.UsageSystemDefault`) next to every mapping, and
the frontend offers a **Reset to system defaults** button (clears the usage
map + default tier). `chat` (archive chat), `rss_classify`, and
`rss_summarize` are wired; mappings for unwired usages are inert until
their call site migrates (see docs/LLMInferencer.md §5). Call sites whose
prompt embeds note content resolve through
`llminferencer.ResolveChatForNotes` (the **privacy guard**: `high_private`
notes force the local LLM). API-keyed chat clients skip the LocalAI
idle-stop machinery.

**Call statistics**: every chat completion in the app (any usage, local or
remote, incl. the note's connection tests) reports through its client-owned
recorder in `internal/llm` into the llm_inferencer-owned ledger
`ct_llm_inferencer_stats` — per-call tokens (backend-reported), routing
source (`note` remote / `local` pin / `config` fallback), model, latency,
and errors. `ResolveChat` and `NewConfigChatClient` attach the DB-backed
recorder; the server attaches the plugin recorder to directly constructed
clients. The note's view aggregates it (per usage×routing×model, recent
calls, local↔remote split, 90-day retention via the `stats_retention` cron
job; `clear_stats` action wipes it). See docs/LLMInferencer.md §6.

**SSRF guard on note-sourced provider URLs**: the note's `base_url` (and
per-tier overrides) is editable through the app by any session — untrusted
input at the same trust level as RSS feed URLs. Clients built from it
(`llm.NewGuardedChatClientWithKey`, the `test`/`list_models` actions, and
batch clients derived via `NewBatchClientFromChat`) dial through the guard
in `internal/llm/ssrf.go`: loopback/private/link-local/multicast/unspecified
plus the CGNAT/Tailscale space `100.64.0.0/10` are refused on the resolved
IP per dial (redirect hops included, so DNS rebinding cannot bypass it).
`validateBaseURL` additionally refuses userinfo/query/fragment and literal
non-public addresses at save time. config.toml-sourced clients stay
unguarded (operator configuration — a LAN/tailnet `[llm] base_url` keeps
working). Escape hatch for self-hosters with an internal provider gateway:
`MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1` (mirrors the RSS/Mastodon hatches).
The nested **jev block** (`jev_base_url`/`jev_model`/write-only
`jev_api_key` columns, plugin schema v2) follows the same rules: decision
usages (catalog `Decision: true` — currently `rss_classify`) bind with
`{jev: true}` and resolve via `ResolveJev`/`ResolveJevForNotes` (any
high_private content note refuses the remote Jev client + warning; chat
resolution ignores jev bindings). See docs/LLMInferencer.md §1a and
docs/RSSReader.md §15.

## MCP Endpoint

`POST /mcp` speaks a minimal MCP streamable-http subset: single JSON-RPC 2.0
messages per request, stateless (no session IDs, no SSE; GET/DELETE return 405),
plain `application/json` responses. Protocol framing lives in `internal/mcp`
(pure, transport-agnostic); tool implementations and auth live in
`internal/server/mcp.go`.

Auth: static bearer token from the `MCP_TOKEN` env var (constant-time compare,
ingest-token pattern) or any regular session token via
`Authorization: Bearer`. Disable with `[mcp] disabled = true` in config.

### MCP Remote Proxy Tunnel (outbound)

MentisEterna usually sits on a LAN behind a firewall; the MCP endpoint is
additionally reachable from the internet through a **relay proxy** running on
a public server. The proxy is NOT built in this repo — `docs/MCPProxy.md`
is the complete requirements document for it. The client side lives in
`internal/mcptunnel/`.

- Enable with `[mcp] proxy_url = "wss://host/tunnel"` (empty = off). Requires
  `[mcp] disabled = false`. Tunnel auth token: the `MCP_TUNNEL_TOKEN` env var
  if set, otherwise a 32-byte random token is generated once and persisted
  in the DB (`secrets` table, key `mcp_tunnel_token`). It is NOT printed by
  default (audit L-18: stdout persists in journald/log shippers); set
  `MENTIS_PRINT_TUNNEL_TOKEN=1` to print it once on first boot.
  `MCP_TOKEN` is never used for the tunnel — the proxy must not hold a valid
  app credential.
- The client dials out once and keeps the WebSocket (subprotocol
  `mentis-tunnel-v1`) alive permanently: PING every 30 s, reconnect with
  exponential backoff (1 s → 60 s cap, ±20 % jitter). Requests run on a fixed
  worker pool (`[mcp] proxy_max_concurrency`, default 8) with a bounded queue —
  overflow is answered with 503 "overloaded", a wedged handler with 504 after
  ~115 s — so a flooding or wedged backend can never wedge the client.
- The proxy relays agent requests as `req` frames; the client rebuilds them
  and runs them through the **regular `handleMCP` handler** — auth, body
  limits, and tool dispatch are identical to the LAN endpoint. **Trust boundary
  (M-22):** the proxy relays the agent's `Authorization` header verbatim, so
  it necessarily observes `MCP_TOKEN` (or a session token) in transit on every
  relayed request. The proxy is a trusted boundary for credential
  confidentiality — operate it yourself or with a trusted party, always use
  TLS, and rotate `MCP_TOKEN` if proxy compromise is suspected. The tunnel
  token itself is never derived from `MCP_TOKEN`, so a proxy compromise does
  not yield tunnel access.
- Tunnel state is reported in `/system/stats` under `mcp_tunnel`.
- Frame/wire reference and proxy acceptance checklist: `docs/MCPProxy.md`.

Tools (all operate on `task`-type notes): `list_todos` (status filter
open/todo/in_progress/done/all, default open), `get_todo` (incl. subtask
checklist), `add_todo` (creates a real task note through the same
`createNoteCore` path as HTTP — embeddings, title generation, live notify),
`set_todo_status`, `toggle_subtask` (both delegate to the task plugin's
`HandleAction`, so validation and `completed_at` semantics are identical).
Notes marked `high_private` are invisible to all of these except `add_todo`:
`list_todos` filters them out and the note-addressing tools refuse with the
same uniform "not found" error as a missing note (L-7: a distinct privacy
error would let any MCP credential holder map note existence, type, and the
privacy flag). MCP responses also cap every free-text field (M-4) and
`add_todo` refuses oversized inputs.

Wiring an MCP client (Mistral Vibe):

```bash
vibe mcp add mentis --transport streamable-http --url https://your-host/mcp \
  --api-key-env MENTIS_MCP_TOKEN --api-key-header Authorization --api-key-format "Bearer {token}"
```

Tests: `go test ./internal/server/ -run TestMCP` and `go test ./internal/mcp/`.

Tunnel (client side): `go test ./internal/mcptunnel/` and
`go test ./internal/server/ -run TestMCPTunnel`.

### Step-by-step (5 steps)

1. **Create the package** — `pkg/notetype/yourtype/yourtype.go`

2. **Implement the `notetype.Plugin` interface**:
   - `ID() string` — unique short name (e.g. `"yourtype"`)
   - `InitSchema(db *sql.DB) error` — create `ct_yourtype_*` tables with `FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE`
   - `Manifest() notetype.Manifest` — static metadata (label, icon, category, sort_order, editor/viewer, actions, capability flags)
   - `CronJobs() []notetype.CronJob` — background tasks (or return nil)

   **Also implement capability interfaces as needed:**
   - `ConfigValidator` / `ConfigSaver` / `ConfigLoader` — if the type has persistent config (set `HasConfig: true` in manifest)
   - `ViewBuilder` — if the type generates computed view data (set `HasView: true` in manifest)
   - `ActionHandler` — if the type supports RPC actions (declare them in manifest and set `HasActions: true`)

   Call `notetype.Register(&YourPlugin{})` in an `init()` function.

3. **Register in the builtins package** — add a blank import to `pkg/notetype/builtins/builtins.go`:
   ```go
   _ "github.com/i5heu/MentisEterna/pkg/notetype/yourtype"
   ```
   The `cmd/server/main.go` already imports the `builtins` package, so no changes needed there.

4. **Add frontend rendering** — create a Vue component at `frontend/src/note-types/yourtype/YourTypeNoteType.vue` that accepts the standard props contract (`note`, `token`, `editing`, `customData`, `uiSchema`) and emits `update:customData` when the user edits data. Add a barrel file `index.js` that re-exports the component.

5. **Register in the note-type registry** — add an entry to `frontend/src/note-types/registry.js`:
   ```js
   {
       id: "yourtype",
       label: "Your Type",
       component: defineAsyncComponent(() => import("./yourtype/YourTypeNoteType.vue")),
       emptyCustomData: () => ({ /* your default shape */ }),
       normalizeCustomData(raw, _note) { /* normalize server payload */ },
       supportsSchemaFallback: false,
   },
   ```
   No changes to `NoteTypeRenderer.vue` or `NotesView.vue` are needed — the registry powers both the renderer lookup and the type picker automatically.

### Critical conventions

- **Table names**: always prefix with `ct_<pluginID>_` (e.g. `ct_recipe_ingredients`).
- **Foreign keys**: always `REFERENCES notes(id) ON DELETE CASCADE`.
  Exception: app-global ledgers that the note only SURFACES (llm_inferencer's `ct_llm_inferencer_stats`: rows exist before/without the note — config-source calls — so theirs must not cascade away with it).
- **Schema versions**: `InitSchema` accepts `notetype.SchemaDB` (implemented by both `*sql.DB` and `*sql.Tx`) and must be idempotent. The server records each plugin's current revision in `plugin_schema_migrations` and runs changed schemas in a transaction. Implement `SchemaVersion() int` and increment it whenever schema logic changes; the default is version 1. A revision describes the complete shape produced by `InitSchema`, so existing databases are adopted safely and a failed revision rolls back its DDL and ledger row together.
- **Config shape consistency**: `ValidateConfig`, `SaveConfig`, and `LoadConfig` must all use the **same JSON structure**. Wrap arrays in an object: `{"items": [...]}` not `[...]`. The test harness catches shape mismatches automatically.
- **Upserts in plugin tables**: DELETE old rows, then INSERT new ones. `INSERT OR REPLACE` with foreign keys can cause issues.
- **Plugin actions (RPC)**: Declare actions in the `Manifest` (with `HasActions: true`) and implement `ActionHandler` on your plugin struct. The server automatically exposes `POST /notes/:id/actions/:actionID` and the legacy `POST /notes/:id/action`.
- **❌ NEVER store plugin config or data in the note body (`updates` table)**. The note body is for user-written markdown content only. Plugin configuration and data MUST be stored in dedicated plugin tables (`ct_<pluginID>_*`). Always create proper tables via `InitSchema` and persist through `SaveConfig`.

### Reference implementations

| Plugin | ID | What it does | Capabilities |
|---|---|---|---|
| `pkg/notetype/example/` | `example` | Minimal checklist with items (label, checked) — best starting point for new plugins | ConfigValidator, ConfigSaver, ConfigLoader |
| `pkg/notetype/recipe/` | `recipe` | Ingredient table (name, amount, unit) + metadata fields | ConfigValidator, ConfigSaver, ConfigLoader |
| `pkg/notetype/recipeoverview/` | `recipe_overview` | Dashboard aggregating all recipes + "Generate Grocery List" RPC action | ViewBuilder, ActionHandler |
| `pkg/notetype/index/` | `index` | Tag-based note index (global or local scope) | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder |
| `pkg/notetype/want/` | `want` | "Wants & Wishes": one desired purchase per note — nullable cost fields (acquisition, operating/month, disposal, potential profit/month, durability years, space m³; NULL = unknown, never zero) in `ct_want_config` + an append-only urge log (`ct_want_log`) fed by the `log_want` ("Today I wanted this") action; `remove_want_log`/`clear_want_log` maintain it. Every action returns the fresh view (log aggregates + server-computed metrics: monthly net, lifetime, total cost of ownership, cost/month, payback — a metric is null whenever an input is unknown; math in `want.ComputeMetrics`) | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder, ActionHandler |
| `pkg/notetype/gridfinity/` | `gridfinity` | Singleton overview dashboard aggregating **all** `want` notes (reads `ct_want_config`/`ct_want_log` directly, like recipe_overview reads recipe tables): per-item urge stats + metrics, summary totals (known values only); search/filter/sort happen client-side (`frontend/src/note-types/gridfinity/dashboard.js`, pure + unit-tested) | ViewBuilder |
| `pkg/notetype/llminferencer/` | `llm_inferencer` | The app's single LLM inference provider note (singleton: OpenRouter / Mistral / any OpenAI-compatible endpoint) with big/middle/small/tiny tier models and usage mappings (`{tier}`/`{model}`/`{local: true}` pin to config.toml); write-only API key; `ResolveChat(db, usage)` resolves globally, falling back to config.toml (the per-usage system defaults are shown in the view); **plus a nested `jev` block holding a SECOND provider (the Jev decision model) at the same time** — decision usages (catalog `Decision: true`, currently `rss_classify`) bind with `{jev: true}` and resolve via `ResolveJev`/`ResolveJevForNotes` (privacy-guarded; chat resolution ignores jev bindings); write-only jev key (`clear_jev_key`); also owns the app-wide **LLM call statistics ledger** (`ct_llm_inferencer_stats`: per-call tokens/routing/model/latency/errors — 90-day retention cron, `clear_stats` action, aggregates + local↔remote split in the view, jev calls count as remote) — see [docs/LLMInferencer.md](docs/LLMInferencer.md) §1a/§6 | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder, ActionHandler, CallStatsRecorder, CronJobs |
| `pkg/notetype/rss/` | `rss` (+ marker type `rss_prompt`) | RSS reader: fetch + full-content extraction + LLM significance evaluation (significance / negativity / personal relevance / humans affected → **0–10 ranking points**) and a telegraph F/O/Q **summarizer** pass (what changed / why / implications, shown on cards); ban words / penalty points / `min_points` / `weights` rules typed in the reader note's body; points-ranked timeline, rejected bucket, `reclassify_all` / `evaluate_missing` / `summarize_missing`) — see [docs/RSSReader.md](docs/RSSReader.md) | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder, ActionHandler, JobEnqueuer, ProgressReporter, CronJobs — see [docs/RSSReader.md](docs/RSSReader.md) |
| `pkg/notetype/mastodon/` | `mastodon` | Minimal Mastodon client (singleton, opened by the app logo): post statuses + read notifications, nothing more. Login is OAuth-ONLY — the authorization-code flow (`start_oauth` action → instance authorize page opened in a **new tab** → `GET /oauth/mastodon/callback` finishes server-side and renders a completion page in that tab while the original tab refreshes from the `notes.changed` broadcast with reason `oauth_completed` — no polling). The stored token never appears in any config payload (the config carries no token field at all); the `clear_token` action ("Disconnect") removes it. Config also holds the notification poll interval and the customizable app identity (`client_name`/`client_website` — the "via <name>" attribution under posts). Notifications are persisted in `ct_mastodon_notifications` (pre-flattened to plain text — never rendered as HTML), kept fresh by the `refresh_notifications` cron + action; `post_status` / `test_connection` actions. Outbound calls go through the same SSRF dial guard as RSS (`MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS=1` escape hatch). | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder, ActionHandler, CronJobs |

## RSS Reader

The `rss` note type puts the whole subsystem in one note (see
[docs/RSSReader.md](docs/RSSReader.md) for the full design):

- **Feeds + settings** live in the note's config (`ct_rss_config` /
  `ct_rss_feeds`); fetched articles in `ct_rss_items` (cascade with the note).
- **Ban words / penalty points** are typed in the reader note's own body as
  user content (`ban: <phrase>`, `<phrase>: <points>`, `threshold: <n>`);
  the plugin only ever *reads* the body. Malformed rule lines surface as
  warnings in the view; plain prose is ignored.
- **Classification prompt** is the only external piece: the body of
  the nearest `rss_prompt` note in the hierarchy (descendants → siblings →
  uncles, nearest wins) — none found ⇒ built-in default prompt, which is a
  **significance-evaluation prompt** (global significance 0.0–1.0 on an
  embedded scale, negativity, personal relevance for Germany/EU +
  cloud/distributed-systems interests, 4× humans-affected estimates in
  millions, reflection paragraph, tags; the `category`/`summary`/`quality`
  keys are parsed from custom legacy prompts but the old summary is
  **discarded** — never stored or rendered; the telegraph digest is the one
  and only summary). Output is structured JSON
  bound to the `[llm.features] rss_classify` feature (medium tier by
  default).
- **Summarizer** is a second LLM pass that produces, per article, a
  **factual anti-clickbait headline** (one grounded declarative sentence;
  the card/modal/saved-note title, original feed title kept as tooltip /
  modal "original" line / meta line) plus telegraph-style `F:`/`O:`/`Q:`
  lines grouped under *What has changed in reality? / Why has reality
  changed? / What are the new implications?*, stored per item in
  `ct_rss_items.summary_json` (canonical keys title/what_changed/why/
  implications) and shown right on the cards and in the article modal. Its
  prompt is **built-in** (`pkg/notetype/rss/summarize.go`), not
  note-resolvable; bound to the `[llm.features] rss_summarize` feature
  (small tier by default). The drain runs after the evaluation drain in the
  same refresh job and is **relevance-gated**: only articles at/above the
  body rule `summarize_min_points:` (default 5.0, 0 = off) are summarized
  (classification must be finished; legacy-unevaluated rows are exempt;
  contentless items complete ungated) — the batch submit applies the same
  gate. Rows predating the feature (`summary_status: ''`) are never
  auto-summarized — the settings' **Summarize missing** action (or, per
  article, the modal's Summarize button, which ignores the gate) queues
  exactly the eligible ones and reports `skipped_below_gate`.
- **Judge selection (Jev path, docs/RSSReader.md §15)**: the body rule
  `judge: auto|jev|llm` picks the evaluation backend per drain — `auto` =
  Jev when the llm_inferencer note's nested jev block yields a resolvable
  `{jev: true}` binding for `rss_classify` (else the LLM classifier),
  `jev` = Jev with an LLM fallback + view warning, `llm` = the chat
  classifier. On the Jev path (`pkg/notetype/rss/jev.go`) one `Decide`
  call per article answers a code-owned question set (significance /
  negativity / relevance / 4× humans-affected + one noul per body `tag:`
  vocabulary entry); dimension values are expected values over the
  calibrated probabilities, confidence = min answer confidence, reflection
  stays empty, tags come from the vocabulary (p ≥ 0.5); results land in
  the same evaluation columns plus `decisions_json`/`confidence`/`judge`
  (plugin schema v2). Mistral batch mode applies to the LLM path only;
  high_private readers never reach Jev (privacy-guarded resolution →
  local LLM fallback).
- **Points**: each evaluated article gets **0–10 ranking points** =
  `10 × (wSig·significance + wRel·relevance + wPos·(1−negativity) +
  wHum·humansTerm) − rule penalties` (weights + `min_points:` floor are body
  rules; defaults sig=0.5 / rel=0.25 / pos=0.15 / hum=0.10, min_points=2.0,
  0=off). The reader timeline defaults to **unread first, ranked by points**
  (read items sink); evaluated items below `min_points` land in the rejected
  bucket (legacy-classified items are exempt — `evaluated` flag). Two maintenance actions in the reader's
  settings (both behind confirmation, both drained by the refresh job's
  classify stage with live ⚡ progress): `reclassify_all` re-queues EVERY
  article (overwrites scores), `evaluate_missing` only the articles without
  an evaluation; the view exposes `counts.evaluated`/`counts.unevaluated`
  (and `counts.summarized`/`counts.unsummarized`/`counts.pending_summarize`
  for the matching `summarize_missing` action — the progress bar is
  stage-aware: ⚡ Evaluating / ✎ Summarizing).
- **Stored article text is viewable inline**: item content is kept out of
  the view payload (size); the `get_item` action returns one article's
  stored content on demand (extracted `full_content` preferred, else the
  feed snippet), and the reader's card title / "Read" button opens a modal
  showing it.
- **Frontend modules**: `RssNoteType.vue` owns the reader, settings, and
  job/progress wiring; `RssArticleModal.vue` renders the article detail and
  digest; `useRssArticle.js` owns on-demand loading, stale-open sequencing,
  and the actions shared by cards and the modal (API collaborators are
  injected; `__tests__/useRssArticle.test.js` pins the workflow). Both Vue
  components import `RssNoteType.css` as scoped styles so the modal's inner
  elements retain the reader's styling.
- One cron job (`rss/refresh_feeds`, `@every 15m`): nil payload refreshes
  due feeds of all readers; payload `{"note_id":N,"force":true}` (from the
  refresh action) force-refreshes one reader. While the evaluation drain
  runs, per-item progress (`{note_id, done, total, finished}`) is streamed
  to the UI over the ws through the injected `ProgressReporter` emitter —
  the reader shows a live "⚡ Evaluating x/y" progress bar. Feed fetches are parallel
  (bounded), classification sequential in ≤25-item batches, retention +
  per-feed trim each run.
- **Mistral Batch API mode** (docs/RSSReader.md §8a): when `rss_classify` /
  `rss_summarize` are bound to the **Mistral provider** and the reader's
  `use_batch` setting is on (default), the two LLM passes run as
  asynchronous Mistral batch jobs (50 % discount, ~15 min turnaround)
  instead of per-article calls — one job per pass over the whole pending
  backlog (`internal/llm/batch.go` client; `pkg/notetype/rss/batch.go`
  pipeline; `ct_rss_batch_jobs` rows; items marked `classify_status` /
  `summary_status = 'queued'` while in flight). Every cron tick polls ALL
  readers' active jobs and applies finished results through the same
  guarded stores as the direct path (a re-pended item is never overwritten
  by a stale result); failures/expiry (25 h) requeue to `pending`. The bulk
  actions ride the same machinery (`evaluate_missing`/`summarize_missing`
  skip in-flight items; `reclassify_all` intentionally re-pends them); the
  per-article modal Summarize button stays direct. Non-Mistral providers
  and local routing always use the direct path. Tests:
  `go test ./internal/llm/ -run TestBatch` and
  `go test ./pkg/notetype/rss/ -run 'Batch|ClassifyStage|SummarizeStage|BulkActions|ViewExposes'`.
- Outbound fetches go through an SSRF dial guard (private/loopback/
  link-local refused; `MENTIS_RSS_ALLOW_PRIVATE_HOSTS=1` escape hatch for
  self-hosters pointing feeds at internal servers).
- **Item links are untrusted URL input** (same trust boundary as the
  mastodon plugin): the `<link>` of every item is controlled by the feed
  publisher — or anyone tampering with a plain-http feed in transit — and
  the UI binds it to `<a :href>` verbatim, so a `javascript:` link would be
  stored XSS. `pkg/notetype/rss/sanitize.go` (`safeURL`) drops everything
  that is not an absolute http(s) URL (≤2048 runes, no control chars) at
  the persist boundary (`prepareItem`, re-checked in `insertFeedItems`)
  and at every read boundary (view, `get_item`, `save_as_note`, classify/
  summarize prompt loaders — covers legacy rows); the frontend re-checks
  through `safeHref` (`frontend/src/note-types/rss/url.js`). The editor
  also warns about plain-`http://` feed URLs (no transport integrity).
  Tests: `sanitize_test.go` + `__tests__/url.test.js`.
- Tests: `go test ./pkg/notetype/rss/` — all LLM/fetch seams are stubbed;
  hermetic (batch pipeline included: the Mistral wire shapes are pinned by
  an httptest stub).

## Mastodon Client

The `mastodon` note type (`pkg/notetype/mastodon/`) is a **minimal client:
post statuses and read notifications, nothing more**. The type is a
**singleton** (manifest `Singleton: true` — same enforcement as
llm_inferencer), and the **app logo in the sidebar header opens it**:
clicking the logo opens the existing mastodon note in the main editor or
creates it on the fly (`openMastodonNote` in NotesView). The logo used to
toggle the shortcuts help modal; that entry point moved to **Options →
"Keyboard Shortcuts"** (a section with a button that opens the shared
`KeyboardShortcutsHelpModal`, listing the notes-view shortcuts from
`frontend/src/shortcutCatalog.js` — the single source of truth the live
NotesView definitions also consume — plus the options-page ones; `Shift+?`
still works on both views).

- **Config** (`ct_mastodon_config`): instance URL (server root, no path), a
  `poll_minutes` throttle (5–720), and the customizable **app identity**
  registered on the instance at OAuth login: `client_name` (the "via
  \<name\>" shown under your posts; default "MentisEterna") and
  `client_website` (where that attribution links; default the project's
  repo). Both are validated (name ≤ 60 chars, website an absolute http(s)
  URL), fixed per app registration — a change applies on the next
  login — and the settings panel hints at that while a token exists. The config payload carries NO token
  field (OAuth-only login): the stored token lives in
  `ct_mastodon_config.access_token`, `LoadConfig` only reports
  `access_token_set`, a config save always preserves it, and the
  `clear_token` action ("Disconnect") removes it.
- **OAuth login** (the ONLY auth path; `pkg/notetype/mastodon/oauth.go`):
  the settings' "Connect with Mastodon" button calls the `start_oauth`
  action (`{instance, redirect_base, client_name, client_website}` — the
  frontend passes `window.location.origin` and the settings draft's app
  identity), which registers the app on the instance
  (`POST /api/v1/apps`, scopes `read:accounts read:notifications
  write:statuses`), stores client_id/secret + a random single-use `state`
  in `ct_mastodon_oauth` (10-min TTL), and returns the instance's
  `/oauth/authorize` URL **plus `redirect_base` — the origin it actually
  registered as the bounce URL** — which the frontend opens in a **NEW TAB**
  (`window.open`); the original tab learns the stored token from the
callback's `notes.changed` broadcast (reason `oauth_completed`) — a
subscription with `sinceSeq` captured before the action, plus a 5-minute
watchdog, no polling.
  The settings panel compares `redirect_base` with the tab origin
  (`redirectBaseMismatch` in `frontend/src/note-types/mastodon/oauth.js`) and
  warns when they differ — the classic case is a `public_base_url` missing
  the port the app is really served on, which bounces the callback to an
  origin that 404s (the login can never complete).
  **Redirect base resolution**: `[server] public_base_url` wins when set
  (the canonical app URL — port-forwards and redirecting proxies can leave
  the browser tab on a localhost origin that must NOT be registered); the
  frontend's tab origin is the fallback. The instance redirects that tab to
  the app origin + `/oauth/mastodon/callback` — a
  **session-cookie-protected server route**
  (`internal/server/oauth_mastodon.go`) that calls the exported
  `mastodon.CompleteOAuth(db, code, state)`: it exchanges the code
  (`POST /oauth/token`), stores the token (existing `poll_minutes`
  survive), caches the account, consumes the state row, and the route
  renders a small dark **completion page** in the OAuth tab ("Logged in as
  @acct — you can close this tab"); the route also broadcasts
  `notes.changed` (reason `oauth_completed`) so the original tab's
  subscription flips `configured` and the settings panel yields to the
  client view.
  Failures render a dark error page with a back-link to the note. The
  callback arrives as a CROSS-SITE redirect (instance → app), so the auth
  cookie must be `SameSite=Lax` — a `Strict` cookie is withheld on that
  first navigation (callback 401s, reload works); pinned by
  `TestHandleLoginSetsLaxCookie`.
- **Actions**: `post_status` (`{status, visibility public|unlisted|private|
  direct}`, default public), `refresh_notifications` (pull the latest 40
  and upsert), `test_connection` (verify_credentials; caches the account
  for the view), `start_oauth`, `clear_token` ("Disconnect").
- **Notifications** (`ct_mastodon_notifications`, cascade with the note):
  flattened rows (type, acct/display_name, avatar, status text + URL).
  Mastodon's HTML content is stripped to plain text server-side
  (`htmlToText`) — the UI never renders raw HTML. **Instance-supplied data is
  untrusted** (federated notifications carry URLs/names from arbitrary remote
  servers): every URL is validated to absolute http(s) (+ length-capped,
  control chars refused) at the persist/emit boundary
  (`pkg/notetype/mastodon/sanitize.go` — `safeURL`/`capText`/`sanitizeAccount`)
  and the frontend binds links through `safeHref`
  (`frontend/src/note-types/mastodon/url.js`) so a `javascript:` URL can
  never become an href. The view reads only the
  local table; one cron job (`mastodon/refresh_notifications`, `@every
  15m`) refreshes every configured note whose `poll_minutes` elapsed
  (payload `{"note_id":N,"force":true}` forces one).
- **SSRF**: outbound calls go through the same private/loopback-refusing
  dial guard as the RSS fetcher; `MENTIS_MASTODON_ALLOW_PRIVATE_HOSTS=1`
  is the self-hosters' escape hatch and the E2E runner sets it for the
  mock instance.

Tests: `go test ./pkg/notetype/mastodon/` (plugintest battery + an
httptest mock instance for actions/oauth/cron), `go test
./internal/server/ -run TestMastodonOAuth` (callback route + completion
page). E2E: `frontend/scripts/e2e/specs/mastodon.mjs` against
`frontend/scripts/e2e/lib/mockmastodon.mjs` (the full OAuth round-trip in
a new tab: the mock instance auto-consents on `/oauth/authorize`, the
popup asserts the completion page, the original tab asserts the
event-driven pickup).

## Archive Chat, Related Notes & the Privacy Flag

Three intertwined features built on the chunked vector index
(`note_search_chunks` + `vss_note_search`) and the LLM inferencer:

### Highly private notes (`notes.high_private`)

- `high_private INTEGER NOT NULL DEFAULT 0` on `notes` — toggled per note via
  `POST /notes/:id/privacy` (🔒 button in the editor toolbar, indicator in
  the note list) or set on create/update (`high_private` in the JSON body;
  omitted = preserved on update).
- **Semantics: a remote LLM provider never receives content of a
  high_private note.** Three enforcement paths:
  - Prompt-embedding call sites (RSS classification: the rss_prompt note body
    is the prompt) resolve via `llminferencer.ResolveChatForNotes(db, usage,
    noteIDs...)`: a remote (`Source: "note"`) binding is downgraded to the
    local `config.toml` client for that call (warning recorded in
    `ResolvedChat`; routing shows as `config` in the stats ledger).
  - Archive chat *excludes* high_private notes from the retrieval context
    when routing resolved remotely; a local/config resolution includes
    everything. The response reports `private_excluded`.
  - **MCP task tools refuse high_private notes entirely** — the external
    agents behind the MCP endpoint must not read or act on them:
    `list_todos` never lists them (the filter is baked into the shared task
    select in `internal/server/mcp.go`), `get_todo` / `set_todo_status` /
    `toggle_subtask` refuse with the same uniform "not found" error as a
    missing or wrong-type note (L-7 — no existence/type/privacy oracle for
    MCP credential holders), and `add_todo` is unaffected (it creates a
    fresh, non-private note). The proxy tunnel runs the same `handleMCP`
    handler, so relayed requests are covered identically.
- Local paths (embeddings, search, related notes, backups) are
  unaffected: the flag only guards outbound remote inference. It also does
  not guard owner-local paths: MentisEterna is single-admin, every
  authenticated HTTP session belongs to the owner, so owner-invoked local
  actions (e.g. the print plugin printing any target note — including
  high_private — to the local USB printer, or returning the preview when
  no printer is attached) are intended behavior and must not be refused.
  Plugin actions are not exposed over MCP (the MCP bridge refuses
  high_private notes and non-task actions).
- Plugintest's notes-table schema carries the column; tests that create
  notes tables manually must include it.

### Archive chat (RAG) — `POST /notes/chat`

- `{"query": "...", "types": [...]}` → NDJSON stream of events:
  `status(retrieve)` → `sources` (with `routing` + `private_excluded`) →
  `status(llm, "Answering with <model>…")` → `thinking.delta*` →
  `answer.delta*` → `answer` (full text + `thinking`) → `done`
  (or `error` + `done`). The completion is STREAMED (SSE,
  `llm.ChatClient.CompleteStream`): thinking is extracted from both
  `delta.reasoning_content`/`delta.reasoning` (DeepSeek-R1/OpenRouter
  reasoning models) AND inline `<think…>` blocks in the content
  (llama.cpp-style), with tags that straddle chunk boundaries split by
  the incremental `thinkSplitter`. The UI shows the model's reasoning
  live in a collapsible block (auto-collapsed once the answer arrives)
  and streams the answer with a cursor; markdown is applied only to
  the settled full answer.
- Retrieval: query embedding (LocalAI) against `searchNoteChunkHits` +
  attachment OCR/STT merges, top 12 candidates, top 8 sources; context =
  numbered excerpts `[1]..[n]` (title/path/body, capped per note and in
  total); the built-in system prompt forces citations `[N]` and honest
  "not in your notes" answers. Handler: `internal/server/chat.go`.
- Routing: the `chat` usage in the catalog (wired, default tier `medium`,
  `[llm.features] chat`), resolved through `ResolveChat` — the inferencer
  note's remote binding wins, `{local: true}` or nothing = local LLM.
- Empty query → 400; no VSS/embedder → `error` event stream.
- Frontend: `ArchiveChatModal.vue` (⚡ in the sidebar header) — per-question
  RAG, source chips navigate via `selectNoteById`.

### Related notes — `GET /notes/:id/related`

- Semantic neighbors: **the note's own stored chunk vectors** (title +
  body chunks from `vss_note_search`, read back via `vec_to_json`, capped
  at 24) are used as the query set against the shared chunk index — **no
  embedding is generated**, the endpoint costs zero LLM/GPU inference
  (the nearest-neighbor search itself is CPU-side sqlite-vec); the
  note itself, its ancestors, and its direct children are excluded (they
  are already visible in the tree — the panel resurfaces forgotten
  connections). Handler: `internal/server/related.go`; response is slim
  (no bodies): `{available, results: [{id,title,type,path,distance,
  updated_at,high_private}]}` — `available: false` without VSS; a note
  with no indexed chunks gets `available: true` + empty results.
- Frontend: "Related notes" chip panel under the open note; loads on note
  selection (`loadRelated`), stale responses guarded by a sequence number.

Tests: `go test ./internal/server/ -run "TestArchiveChat|TestGetNoteRelated|TestSetNotePrivacy|TestMCPHighPrivateWall"`
(`TestGetNoteRelatedGeneratesNoEmbedding` pins the zero-embedding contract),
`go test ./pkg/notetype/llminferencer/ -run "HighPrivate|ResolveChatForNotes"`, and
`go test ./pkg/notetype/rss/ -run TestClassifierPrivate`.

## Frontend Note-Type Architecture

Note-type rendering is powered by a **registry** in `frontend/src/note-types/registry.js`. This is the single source of truth — it drives both the type picker in `NotesView.vue` and the renderer lookup in `NoteTypeRenderer.vue`.

### Theming — dark mode only

The app has a **single dark theme** (no light mode, no toggle): a
curves — a
**terminal aesthetic** — monospace type everywhere (`--font-mono`), near-black
surfaces, cyan/teal accents with the amber as the single hot accent, thin
1px borders, sharp corners (radius system: **2px** chips/badges,
**3px** inputs/buttons/small controls, **4px** panels/modals — no pills, no
999px circles), uppercase micro-labels, and a subtle CRT
scanline overlay (`body::after` in `App.vue`). `App.vue` sets
`:root { color-scheme: dark }` and defines the tokens below — note there is
**no `--bg-color` / `--bg-color-secondary` variable** (historical components
name it and silently eat their fallbacks, which breaks when the fallback is
light — e.g. a white modal panel). Style anything new from these tokens:

| Token | Value (fallbacks in parens) | Use for |
|---|---|---|
| `--panel-bg` (#041019) / `--raised-bg` (#082029) | dark surfaces | modal/panel backgrounds, badges/chips instead of light grays |
| `--html-bg` (#01070c) / `--body-bg` (#021219) | page layers | full-bleed backdrops |
| `--font-color` (#cbe8dc) / `--font-color-secondary` (#7aa695) | text | primary/secondary text |
| `--border-color` (#143c46) | borders | outlines, dividers |
| `--accent-teal` (#3fe0cf) | accents | in-body links, highlights, focus glow, prompt glyph |
| `--font-mono` (ui-monospace, JetBrains Mono, … ) | type | everything — the base body font |
| `--shadow-color` (rgba(3,16,20,0.75)) | shadows | panel/elevation shadows |

Rules of thumb: never hardcode white/light backgrounds (`#fff`, `#fff8`, light
rgba overlays like `rgba(255,...)`); translucent tint badges (e.g.
`rgba(217,83,79,0.25)` for "banned") are fine — they render on dark surfaces.
Modal/reference styling: `DeviceTeleportModal.vue` (overlay
`rgba(0,0,0,0.6)`, panel `--panel-bg` + `--border-color` + `--shadow-color`,
z-index 2050).


### File structure

```
frontend/src/note-types/
├── registry.js                          # Single source of truth
├── shared/
│   ├── SchemaNoteType.vue               # Schema-driven rendering fallback
│   ├── UnsupportedNoteType.vue          # Unknown-type fallback
│   ├── useNoteTypeSync.js               # Shared note-identity/deep-echo draft sync (unit-tested)
│   └── usePluginAction.js               # Shared composable for RPC calls
├── recipe/
│   ├── RecipeNoteType.vue               # Ingredient/details editor + hydration/print orchestration
│   ├── ingredientModel.js               # Pure normalization/sorting/scaling/formatting (unit-tested)
│   ├── recipeImport.js                  # Static JSON import schema + example (unit-tested)
│   ├── RecipeNoteType.css               # Scoped editor styles
│   └── index.js
├── recipe_overview/
│   ├── RecipeOverviewNoteType.vue       # Grocery dashboard template + API/state orchestration
│   ├── grocery.js                       # Pure grocery transformations (unit-tested)
│   ├── ingredientReview.js              # Pure ingredient-review drafts (unit-tested)
│   ├── shared.js                        # Normalization + rating helpers (unit-tested)
│   ├── RecipeOverviewNoteType.css       # Scoped dashboard styles
│   └── index.js
├── taskoverview/
│   ├── TaskOverviewNoteType.vue         # Dashboard template + config/RPC/event wiring
│   ├── taskScoring.js                   # Pure config/scoring/date/format helpers (unit-tested)
│   ├── TaskOverviewNoteType.css         # Scoped dashboard styles
│   └── index.js
├── example/
│   ├── ChecklistNoteType.vue            # Checklist editor
│   └── index.js
├── gridfinity/
│   ├── GridfinityNoteType.vue           # Wants dashboard (search/filter/sort)
│   ├── dashboard.js                     # Pure filter/sort/format logic (unit-tested)
│   ├── normalize.js                     # Server-payload normalization
│   └── index.js
├── rss/
│   ├── RssNoteType.vue                  # Reader shell: filters, settings, job/progress wiring
│   ├── RssArticleModal.vue              # Article detail/digest modal
│   ├── useRssArticle.js                 # Article loading + shared card/modal actions (unit-tested)
│   ├── RssNoteType.css                  # Scoped reader + modal styles
│   ├── timeline.js                      # Pure filter/sort/format logic (unit-tested) —
│   │                                    #   same pattern as gridfinity/dashboard.js
│   ├── RssItemCard.vue                  # one timeline card
│   ├── url.js                           # feed/item URL trust boundary (unit-tested)
│   └── index.js
├── mastodon/
│   ├── MastodonNoteType.vue             # Settings (instance; OAuth login opens
│   │                                    #   the authorize page in a new tab and
│   │                                    #   refreshes from the oauth_completed
│   │                                    #   broadcast) / composer +
│   │                                    #   notifications timeline
│   ├── url.js                           # safeHref/notifHref — http(s)-only URL
│   │                                    #   trust boundary for instance links (unit-tested)
│   ├── oauth.js                         # redirectBaseMismatch — compares the
│   │                                    #   registered OAuth bounce origin with the
│   │                                    #   tab origin (unit-tested); feeds the warning
│   └── index.js
├── index/
│   ├── IndexNoteType.vue                # Tag index viewer
│   └── index.js
└── want/
    ├── WantNoteType.vue                 # Cost fields + "Today I wanted this" log
    └── index.js
```

### Notes view decomposition

`views/NotesView.vue` is the orchestration shell; its responsibilities live
in composables (state + logic, all API functions injected via options for
testability) and child components (templates + scoped CSS):

```
frontend/src/
├── views/NotesView.vue                  # shell: selectNote/newNote/save wiring, shortcut
│                                        #   wiring, live-sync wiring, layout
│                                        #   (styles live in views/styles/notesview/*.css)
├── views/styles/notesview/              # NotesView's scoped styles, split by UI region:
│   ├── layout.css                       #   .layout shell + anchors (shared with the sidebar)
│   ├── sidebar.css                      #   notes list, search, type picker
│   ├── editor.css                       #   privacy toggle, related panel, editor, title,
│   │                                    #   parent selector
│   ├── note-body.css                    #   monaco surface, markdown view
│   ├── panels.css                       #   children panel, modal, history
│   ├── mobile.css                       #   responsive layout + phone tap-target floor
│   │                                    #   (shared with NotesSidebar)
│   ├── chat-composer.css                #   quick reply bar
│   └── theme-overrides.css              #   terminal aesthetic overrides (shared with the sidebar)
├── views/notesViewSearch.js             # pure search helpers + streamed search runner
├── views/notesViewShortcuts.js          # shortcut catalog definitions + dispatch factory
├── views/noteMarkdown.js                # shared markdown renderer + media-tag post-processing
├── format.js                            # fmtDate / fmtDateFull / formatBytes
├── styles/chat.css                      # GLOBAL chat/message/composer/markdown styles shared by
│                                        #   the main pane and ThreadSidebar.vue (imported in main.js)
├── components/NotesSidebar.vue          # left sidebar: header, search, note list
├── components/ThreadSidebar.vue         # right thread pane (state via props from the shell)
├── components/NoteLinkSearchPopup.vue   # the [[ link popup (one component, was 3 template copies)
└── composables/
    ├── useNoteEditor.js                 # selected note + editable fields + save/create
    ├── useNoteRefresh.js                # note-list, ancestor, selected/thread refresh workflows
    ├── useNoteSearch.js                 # sidebar search state/type picker/keyboard mode
    ├── useParentSearch.js               # parent picker state + streamed search
    ├── useSearchListKeyboard.js         # shared arrow/enter/escape dispatch (sidebar/parent/link)
    ├── useNoteTags.js                   # manual + auto tags
    ├── useNoteChildren.js               # children feed of the selected note
    ├── useReplyComposer.js              # quick-reply composer (creates child notes)
    ├── useThreadSidebar.js              # thread state, reply composer, Ctrl-double-tap
    ├── useNoteHistory.js                # inline history toggle/restore
    ├── useRelatedNotes.js               # semantic neighbors (stale-response guarded)
    ├── useAttachmentUploads.js         # attach modal, drag-drop/paste inline uploads
    ├── useNoteUrlSync.js                # /note/<id:slug>[/thread/<id:slug>] routing
    ├── useMobileLayout.js               # 767px breakpoint + sidebar drawer
    ├── useAdminAction.js                # busy/err/ok triplet for OptionsView admin actions
    │                                    #   (run(fn) never rejects; string result = ok message)
    └── (pre-existing: useNoteLinkSearch, useKeyboardShortcuts, useNotesLiveSync,
        useUploadQueue, useLiveStatus)
```

`NotesSidebar.vue` receives state and callbacks through props; `searchQuery`
and `showArchiveChat` use `defineModel`, and `registerSearchInput` preserves
the parent's input ref. It imports the shared scoped `layout.css`,
`sidebar.css`, `mobile.css`, and `theme-overrides.css` itself because a
parent's scoped CSS does not reach a child component's inner elements.
`notesViewShortcuts.js` receives late-bound keyboard handlers to avoid setup
cycles. The view keeps a hoisted `loadNotes()` delegate because earlier
composables receive that function during setup, before the `useNoteRefresh`
store exists.

Composable convention: each factory takes a plain options object — `token` as
a ref, API functions injected (never imported inside the composable), refs it
does not own passed in, and cross-composable callbacks as late-bound wrappers
(`() => keyboard.handleArrowShortcut(event)` style) since wiring order is
constrained by cycles. New composables get Jest tests in
`src/__tests__` (node env, no DOM). `scripts/audit-vue-bindings.mjs` checks
that every template identifier resolves against script setup — run it after
template surgery: `node scripts/audit-vue-bindings.mjs src/views/*.vue
src/components/NotesSidebar.vue`.

### Options view decomposition

`views/OptionsView.vue` keeps the settings template and top-level wiring.
Its responsibilities live in `composables/useOptionsAdmin.js` (admin actions),
`composables/useDevicePairing.js` (device identity, QR, clipboard, and camera
pairing), `composables/useJobStats.js` (event-driven job stats), and
`views/optionsShortcuts.js` (static shortcut metadata + help items). Scoped
styles live in `views/styles/optionsview.css`; the composables and shortcut
module have Jest tests in `src/__tests__`.

### Frontend lint bar

ESLint (flat config, `frontend/eslint.config.js`) runs `npm run lint` —
**zero findings** is the bar, in CI too. Config philosophy: bug-catching
rules only (js recommended + vue `flat/essential` + hand-picked robustness
rules); the vue recommended tier's template-layout rules are deliberately
off because they fight the repo's 4-space template style. Conventions the
config encodes: underscore prefix (`_foo`) marks intentionally-unused
params/catch bindings; `v-html` on sanitized app-generated markdown is
allowed; props without defaults stay allowed (adding defaults would change
Vue 3 behavior).

### Browser E2E (headless Chromium)

`node scripts/e2e-verify.mjs` boots the real server against a throwaway
SQLite DB + the built FrontEndDist and drives the app in headless
Chromium (system binary via `CHROME_PATH`, default
`/usr/bin/chromium-browser`; snap Chromium cannot read `/tmp`, so the
browser profile lives under `$HOME`). It logs in through the real UI
(password login → "Skip for now" passkey prompt → NotesView), creates +
saves a note through Monaco, probes the computed styles of one element
per scoped-CSS region, drives an OptionsView admin action end-to-end
(busy state observed mid-flight), and writes `report.json` + screenshots
to `--report-dir`. Exit 0 = clean.

Refactor workflow: run it against a build before and after a change
(`--label`, `--server-dir` to point at another tree's FrontEndDist) and
diff the reports; a CSS/template refactor must keep the probes identical
(the NotesView style split shipped with all 11 probes matching and a
0-pixel screenshot diff). It catches what unit tests, ESLint, and the
binding audit cannot — its first run found nested-ref bindings that made
every OptionsView admin button permanently disabled.

Gotchas encoded in the harness: new notes are drafts (type into Monaco +
Save before anything lands in the DB); navigating away from a dirty note
pops a native `confirm()` (auto-accepted, logged); the pre-login
`GET /session` 401 is filtered as expected noise; the snap home interface
DENIES writes to top-level HIDDEN dirs in `$HOME` (apparmor
`owner @{HOME}/[^s.]**`), so browser profile dirs must NOT start with a
dot — use plain `~/mentis-e2e-*` names.

The lint bar does not run it in CI (needs a Chromium binary); run it
manually after template-heavy surgery.

### Browser E2E feature suite (headless Chromium, all features)

`node scripts/e2e-run.mjs` (or `make e2e`, `npm run test:e2e`) runs the
full feature suite: 19 spec modules in `frontend/scripts/e2e/specs/`,
**141 cases**, ~220 s, against the real server + real UI. Fresh throwaway
SQLite DB, built FrontEndDist, headless Chromium; exit 0 only if every
case passes. `--filter SUBSTR` runs one spec, `--report-dir` receives
`report.json` + failure screenshots.

**Suite integrity guard**: `node scripts/e2e-import-check.mjs`
(`npm run check:e2e-imports`, also a CI step) — every lib/spec module
must import from a fresh checkout, the runner's `specFiles` list must
match `specs/` exactly (a forgotten entry = a spec that silently never
runs), both entry points must parse, their relative imports must exist,
and every suite file must be **tracked by git** (a gitignored file passes
everything locally and vanishes on clone — exactly how the original
`lib/` accident shipped: the root `.gitignore` pattern `lib/`, meant
only for the prebuilt SQLite extension, silently excluded
`frontend/scripts/e2e/lib/` for 8 commits). Run it after adding/renaming
specs or touching `.gitignore`.

```
frontend/scripts/e2e-run.mjs          # runner: boots everything, runs specs
frontend/scripts/e2e/specs/*.mjs      # one module per feature area
frontend/scripts/e2e/lib/
├── server.mjs    # boot the Go server (throwaway DB, configExtra)
├── browser.mjs   # chromium launch + instrumented pages (NON-hidden profile!)
├── app.mjs       # login/createNote/startEdit/saveNote/typeBody/selectNote…
├── mockllm.mjs   # OpenAI-compatible mock: /v1/embeddings (deterministic
│                 #   2560-dim word-hash vectors), /v1/chat/completions
│                 #   (per-usage canned answers; SSE when stream:true —
│                 #   reasoning frame + word deltas + usage + [DONE]),
│                 #   /v1/models
├── mockfeed.mjs  # local RSS feed + article pages
├── mockmastodon.mjs  # mock Mastodon instance: verify_credentials / post /
│                 #   notifications (SSRF guard lifted via env var)
├── layout.mjs   # mobile layout audits: horizontal overflow, tap-target
│                 #   sizes, modal fit + screenshot capture
├── pixels.mjs   # PNG decoder + brightness stats — the dark-theme check:
│                 #   a screenshot that lights up means a light fallback
└── report.mjs   # test runner, watchdogs, assert/assertEventually, JSON report
```

The mock LLM is what makes the LLM- and embedding-backed features fully
testable end-to-end: search (semantic section), related notes, archive
chat (RAG with cited sources), auto tags, note titles (never asserted —
explicit titles are always set), task `generate_subtasks`, RSS
classify + summarize (exact camelCase JSON / F/O/Q shapes from
`internal/llm` + `pkg/notetype/rss` parsers), and the llm_inferencer
note's connection test. Deterministic embeddings hash words into the
2560-dim space, so notes sharing rare words land as semantic neighbors.
The app server is pointed at the mock via `[llm] base_url` with
cooldowns/retries zeroed and idle-stop disabled.

Coverage: auth (bad/good password, passkey skip, session persistence),
note CRUD (draft→save, body edit, rename, pin, privacy, delete modal),
markdown rendering, hierarchy (composer child, breadcrumbs, parent picker
search + clear, + Child), `[[` note links (popup → insert → navigate),
search (streamed title/semantic sections, keyboard nav, `.i`/`.t` modes),
tags (manual chips) + inline history (restore) + auto tags, attachments
(modal + graceful media-not-configured error), thread sidebar (open,
reply, Ctrl-double-tap, Escape), related notes + archive chat, URL
routing (deep links, `/note/new`, popstate), keyboard shortcuts,
RSS (add feed → refresh → items → classification points → summary digest
→ article modal → read toggle), mastodon (logo opens the singleton note,
OAuth login in a new tab, test connection, post, notifications
timeline, hidden-from-picker — against the mock instance), note types (checklist, task + subtasks,
want, index, gridfinity, recipe, recipe_overview grocery list, home mind
dump, print, llm_inferencer singleton + test connection + hidden-from-
picker), OptionsView (all sections, AI status vs mock, backup outcome,
leftovers), cross-device live sync (ws indicator, remote-save refresh,
edit-presence banner, live typing — two browser CONTEXTS, see below),
device teleport (pairing handshake through the real relay with a
PairRequestModal accept, online delivery to the inbox, offline queue +
drain on reconnect), **mobile verification pass** (see below), logout.

**Mobile verification pass** (`specs/mobile.mjs`, 21 cases): runs the app
at phone viewports with full mobile/touch emulation (375×812 primary,
320×568 small phone, 667×375 landscape, 768×1024 desktop-breakpoint
regression) and checks function AND looks:

- **Function**: landing list → drawer → ☰/✕, + New Note from the drawer
  (which must close it behind itself), editor CRUD through Monaco, note
  selection from the drawer, quick-reply composer, child → navigation
  (selects in the main view — no thread sidebar on mobile), checklist
  tick, recipe ingredients, archive chat ask/answer, teleport/[[ popup/
  shortcuts/attach modals, options + Back to Notes, full login at 320px.
- **Layout audits** (`lib/layout.mjs`): no element may stick out past the
  right viewport edge and the document must not scroll horizontally —
  asserted on every screen AND on a sweep over every note of every type
  earlier specs left in the DB (the mobile spec runs late for exactly
  that reason); notes-screen tap targets are asserted at 40px and Options
  controls at 28px (dense `.btn-sm` rows excepted); every overlay must fit
  the viewport.
- **Looks audits** (`lib/pixels.mjs`): every screenshot is decoded and
  must be predominantly dark with < 5% near-white and < 30% mid-bright
  pixels — a light-background fallback (the classic historical
  `--bg-color` bug) lights the shot up and fails the case. A gallery of
  ~18 screenshots lands in `<report-dir>/mobile-gallery/` (+gallery.json
  with per-shot stats) for human inspection. Informational messages use
  `ctx.note` and land in `report.notes`; `report.warnings` is reserved for
  actual regressions.

Suite conventions and hard-won gotchas (all encoded in the harness):

- **Watchdogs everywhere**: every test is bounded (240 s) and every spec
  (600 s) — a hung await becomes a failure with a screenshot, never a
  stuck run.
- **Monaco typing** (`lib/app.mjs typeBody`): wait for
  `.body-monaco .monaco-editor`, click, settle 400 ms (Monaco focuses its
  edit context asynchronously; early keystrokes land in the previously
  focused element), type with `delay: 20` (faster key events get dropped
  by the snap-Chromium input pipeline), press Enter BETWEEN lines
  (puppeteer's `type()` does not map `\n`), then poll `.view-lines` for
  the first line — normalized: Monaco renders spaces as U+00A0 and
  `.view-lines` concatenates line divs WITHOUT separators.
- **Children never appear in the sidebar** (`rootNotes` filter):
  composer-created children are opened via their feed author click
  (`.message-author.clickable`) or the parent picker — never
  `selectNoteByTitle`.
- **The sidebar list lags behind composer-created notes**: don't wait
  for the child in the root list.
- **Live sync needs two browser CONTEXTS** (`ctx.openDevice()`): pages
  in the same context share one ECDH device id, and the frame handlers
  ignore frames tagged with their own device id.
- **Job-completion events race action responses**: a fast job (the
  generate_subtasks run finishes in ~1 ms) broadcasts its `jobs.changed`
  event BEFORE the action POST's response reaches the page — a frontend
  that only arms its listener after the POST resolves will miss the
  event. This race is closed structurally now: components capture
  `liveSeq()` before the action and subscribe via the bus with
  `sinceSeq`, which replays the missed event from the bus log (see the
  Live Event Stream section). Belt-and-suspenders: if you ever do poll
  `GET /jobs` again, note the two shapes: the live `RunEvent.run_id` vs
  the `/jobs` list's `Run.id`.
- **Embedding-backed E2E waits for exact jobs**: note save returns before
  `vss_index` finishes. `waitForNoteIndexed(page, id)` polls `GET /jobs` only
  inside the E2E harness and matches `job_name` plus `payload.note_id`; list
  rows use `id`, while live `RunEvent` frames use `run_id`. Production
  components still use live events, never this polling helper.
- **WebAuthn is untestable from an IP origin**: Chromium rejects
  `credentials.create/get` when the RP ID is not registrable to the
  origin. The harness serves 127.0.0.1 while `lib/server.mjs` pins
  `[auth] webauthn_rpid = "localhost"` in the base config (go-webauthn
  v0.18+ refuses IP-literal RP IDs, and without the pin the server would
  boot with passkeys disabled) — so the server runs webauthn-enabled but
  the ceremonies still fail client-side; the passkey case asserts the
  inline rejection instead; if the harness ever gets a hostname, replace
  it with real register+login cases via a CDP virtual authenticator
  (params must be NESTED: `WebAuthn.addVirtualAuthenticator`,
  `{options: {...}}`).
- **The harness sets `[server] public_base_url`** (http://127.0.0.1:PORT,
  same origin as the tab): the mastodon OAuth hardening derives the
  redirect base from it and refuses `start_oauth` when unset. Loopback
  http keeps cookies non-Secure and trusted-host enforcement off, the
  explicit `webauthn_rpid` pin still wins, and `PublicBaseURL` has no
  consumer besides the mastodon OAuth code — do not remove it or the
  mastodon spec's OAuth round-trip fails deterministically.
- **Type-label chips have two legitimate labels**: the static registry
  label vs the server manifest's (fetchAndMergeManifests overwrites
  registry labels from GET /note-types at startup) — which one a surface
  shows depends on when its getTypeOptions() snapshot ran. Assert either
  (see the hierarchy regression case).
- **The teleport modal must be open to receive**: chunks completing
  while the receiving modal is closed land in the module-level inbox and
  are delivered when the modal opens (audit M-9 fix); the offline
  queue test therefore asserts the server-side queue draining
  (`GET /devices` queued counts), not an inbox item after a cold boot.
- **Chromium does not flip `video.ended` when a MediaStream's tracks
  stop** — a scan/capture loop must also watch
  `tracks.some((t) => t.readyState === "live")` or it spins to its
  deadline on a frozen frame (see `pairing.js scanQRFromCamera`). The
  QR-preview E2E case relies on this: it stops the tracks to end the
  scan deterministically.
- **Camera/mic ARE E2E-testable**: `browser.mjs` launches Chromium with
  `--use-fake-ui-for-media-stream --use-fake-device-for-media-stream`
  (auto-granted, synthetic frames — no real device needed). This only
  works because the server's `Permissions-Policy` allows
  `camera=(self)` for app pages (the QR scanner captures in the SPA's
  top-level document; `camera=()` made getUserMedia fail with a
  permissions-policy violation — the guard test in
  `security_test.go` pins this). Microphone stays locked to
  `/recordaudio/`.
- Snap-confined headless Chromium's `clipboard.writeText` can hang
  without resolving: don't assert the "Copy code" outcome; the pairing
  code is reconstructed from `localStorage` exactly like
  `device/pairing.js sharePayloadText()`.
- Notes saved through the UI always get explicit titles: blank titles
  would be auto-generated by the (mock) LLM and break list lookups.
- **Monaco steals focus on mount** (`autoFocus: true`): typing the note
  title while the body editor is still lazy-mounting loses every
  keystroke after the first — notes save with one-character titles and
  every later title lookup fails. `createNote` waits for
  `.body-monaco .monaco-editor` + a 400 ms settle and types with
  `delay: 20`; any new note-creation helper must do the same.
- **Monaco's virtualization layers report absurd widths**
  (`div.lines-content` spans up to 16777215px, the CSS int max) while
  being clipped inside the editor's own scrollable: the overflow audit
  skips everything inside `.monaco-editor`.
- **Mobile ☰ only exists with a note open**: on the no-selection landing
  screen the sidebar IS the screen — notes open by a plain list tap;
  the drawer (and its ☰/✕) only exist once a note is selected.
- **`page.evaluate` returns a Promise**: comparing it directly against a
  string is always false — the poller must `await` inside an async
  arrow (`(await page.evaluate(...)) === expected`), or do the
  comparison inside the browser function.
- **`.btn-sm` is deliberately exempt** from the mobile tap-target floor
  (dense list rows), and the audit skips it explicitly. Notes screens assert
  40px; Options asserts 28px for every non-exempt control. The 40px floor lives
  in the `@media (max-width: 767px)` block of
  `views/styles/notesview/mobile.css` (+ a max-width: 600px block in
  `views/styles/optionsview.css`) and covers every button class family, inputs,
  selects and textareas — not just `.btn`. It uses explicit pixels because the
  15px root font makes 2.5rem only 37.5px.

**This suite earns its keep**: its first full runs found three real,
shipped bugs — (1) the Monaco migration never passed its created model to
`monaco.editor.create`, so every typed note body silently saved as empty;
(2) the global shortcut handlers ate Enter and Ctrl+A inside the editor
because Monaco's EditContext keeps focus on a plain DIV that
`isEditableElement` did not recognize — users could not type newlines;
(3) `GET /jobs/stats` 500'd on any server that had completed a job in
the last 24h (SQLite AVG returns float64; the scan wanted int64) — the
OptionsView Job Queue silently rendered nothing. The 22-case gap-fill
extension found four more (task `SaveConfig` INSERT column swap,
NoteTypeRenderer view-over-config merge wiping llm_inferencer provider
config, the generate_subtasks job-event race, an unguarded
`noteTypeLabel` find crashing NotesView renders). **The mobile pass found
four more**, all real on phones: (4) `newNote()` never closed the mobile
drawer — tapping + New Note left the fresh editor hidden behind it;
(5) the phone tap-target floor covered only `.btn` while most of the
app's buttons use `.btn-ghost/.btn-amber/.btn-danger/.btn-primary/
.icon-btn` — the sidebar ⚡/⚙ sat at 27×26px and + New Note at 28px;
(6) the monospace app title is one unbreakable word, so the sidebar
header row overflowed the 320px drawer and pushed ✕/⚙ past the
viewport edge; (7) OptionsView had no phone control sizing at all —
its ≤600px block set paddings but no tap-target/input floor.
**User-reported round** (screenshots): (8) the sidebar header was
actually broken at EVERY width — the row (logo + 192px title + ws
badge + ⚡ + ⚙ ≈ 420px) never fit the 18em sidebar, whose
`overflow: hidden` silently clipped ⚙ out of view on desktop too; the
title now shrinks with ellipsis at all widths and the "77 ms" latency
text hides below a 26em sidebar (container query on `.sidebar`; the
dot + tooltip stay). (9) the JobQueue running-icon spun a TEXT glyph
(⟳) whose ink sits off-axis in most fonts (some render it like a "Q")
— a spinning glyph always wobbles; replaced with a border-ring spinner
(centered by construction, font-independent). The suite's
`assertHeaderButtonsInsideSidebar` regression case guards (8): the
viewport-level overflow audit CANNOT see `overflow: hidden` clipping
inside a narrower container — only a sidebar-scoped rect check can.

### Component contract

Every note-type component receives the same props:

| Prop | Type | Purpose |
|---|---|---|
| `note` | Object | The full note object (for id, title, metadata) |
| `token` | String | Auth token for API calls |
| `editing` | Boolean | Whether the user is in edit mode |
| `customData` | Object | The note-type-specific payload (source of truth for rendering) |
| `uiSchema` | Object | Optional UI schema for schema-driven fallback |

Emits:

| Event | Payload | Purpose |
|---|---|---|
| `update:customData` | Object | Emitted when the user edits data — parent saves it |
| `selectNote` | noteId | Navigate to a linked note |

### Registry entry shape

```js
{
    id: "yourtype",                          // matches backend plugin ID
    label: "Your Type",                       // picker label
    component: defineAsyncComponent(...),      // lazy-loaded Vue component (or null)
    emptyCustomData: () => ({ ... }),          // default payload for new notes
    normalizeCustomData(raw, note) { ... },    // normalize server payload
    supportsSchemaFallback: false,             // use SchemaNoteType if no component
    defaultChildType: "task",                  // (optional) type to pre-select when adding a child
    lazyChildren: false,                       // (optional) show "Load children" button instead of auto-loading
}
```

**Optional fields:**

| Field | Default | Purpose |
|---|---|---|
| `defaultChildType` | none (→ `"standard"`) | When a child note is created under this type, the child's type picker defaults to this value. Useful for overviews (e.g. `task_overview` → `"task"`, `recipe_overview` → `"recipe"`). |
| `lazyChildren` | `false` | When `true`, children are not auto-fetched on note selection. A "📋 Load children" button is shown instead. Use for overview/dashboard types where the children list isn't the primary interaction. |

### How `NoteTypeRenderer.vue` resolves rendering

1. If the type has a `component` in the registry → render it with the standard props.
2. Else if the type has `supportsSchemaFallback` and a `uiSchema` → render `SchemaNoteType.vue`.
3. Else if the type is unknown (not in the registry) → render `UnsupportedNoteType.vue`.
4. Else (known type with no custom component, e.g. `standard`) → render nothing (the body textarea handles everything).

### Guard pattern for echo-back loops

Components that hydrate local state from the `customData` prop AND emit `update:customData` on local edits must break the feedback loop:

```
local edit → emit → parent sets customData → prop change → hydrate → deep watcher → emit → ...
```

Use `note-types/shared/useNoteTypeSync.js`: it hydrates on `props.note.id`, compares canonical deep snapshots rather than object identity (the renderer creates a fresh merged object on every recompute), suppresses hydration/parent echoes, and still accepts genuine external updates. `TaskNoteType.vue`, `RecipeNoteType.vue`, and `LlmInferencerNoteType.vue` are the reference migrations; `frontend/src/__tests__/useNoteTypeSync.test.js` pins the round-trip contract. Components with several local refs can use the `sources`/`readDraft`/`applyDraft` adapters, and `serialize` must preserve the exact persisted payload shape (including write-only and UI-only field rules).

## Testing Plugins

### Automatic test harness (`pkg/notetype/plugintest/`)

Every plugin gets a free test battery. Create a single test file:

```go
// pkg/notetype/yourtype/yourtype_test.go
func TestYourPlugin(t *testing.T) {
    plugintest.Run(t, &YourPlugin{}, plugintest.TestData{
        ValidPayload:   `{"things":[{"name":"Foo"}]}`,
        InvalidPayload: `{"things":[{"name":""}]}`,
    })
}
```

This runs multiple sub-tests: ID validity, registry presence, ID uniqueness, schema idempotency, schema-after-notes-table, cron job validity, **manifest validation**, **config round-trip** (for plugins with config), **view builder** (for plugins with view), and **action handler** (for plugins with actions).

**The most important check**: `Config_RoundTrip` calls `SaveConfig` → `LoadConfig` → `ValidateConfig`. If the loaded config fails validation, the test fails.

### Helper functions

```go
// Open an in-memory DB with notes table + plugin schema, auto-cleaned up.
d := plugintest.DB(t, &YourPlugin{})

// Insert a note and get its ID.
noteID := plugintest.CreateNote(t, d, "My Note", &YourPlugin{})
```

### Running plugin tests

```bash
go test ./pkg/notetype/...                          # all plugins
go test ./pkg/notetype/recipe/ -run TestRecipePlugin # single plugin
go test ./pkg/notetype/... -v                        # verbose: see every sub-test
```

## Commands

### Go backend
```bash
go build ./cmd/server/       # build server binary
go run ./cmd/server/         # run server (default: :8080, DB: mentis.db)
go run ./cmd/backfill/       # backfill embeddings for notes missing them
go run ./cmd/restore/ backups/mentis-2026-05-12T03-00-00.db.enc mentis_restored.db  # restore a backup
go test ./...                # run all tests
go test ./internal/db/       # test a specific package
go test ./internal/server/ -run TestNotesSearch  # run a single test
go test ./pkg/notetype/...   # run all plugin tests (harness + built-in plugins)
go test ./pkg/notetype/recipe/ -run TestRecipePlugin  # run a single plugin's tests
```

### Frontend
```bash
cd frontend
npm install
npm run dev      # dev server with proxy to :8080
npm run build    # outputs to ../FrontEndDist (what the Go server serves)
npm test         # jest suites
npm run lint     # eslint — zero findings is the bar (config: eslint.config.js)
```

### Browser extension
```bash
make test-ext    # dependency-free node:test suites
make check-ext   # syntax + manifest/reference + git-tracking integrity
make build-ext   # package dist/chrome and dist/firefox (dist/ is gitignored)
make e2e-ext     # real-Chromium options UI + page/top-frame/iframe capture + API verification
```

### Test and build commands
```bash
make test-standard  # focused Go/Jest/extension regressions; enforced below 5 s
make test-standard-warmup  # optional cold-cache warm-up (Go build/test + jest transform cache)
make test-race      # race detector for server/jobs/db/media/backup (also in CI)
make test           # alias for test-standard
make test-full      # make check + both real-Chromium E2E suites
make check          # build + vet + lint + all unit/integrity tests + script self-tests + frontend/extension builds
make build          # go binary + frontend production build + browser-extension packages
```

The standard entry point is `scripts/test-standard.mjs`; its declarative test
manifest is `scripts/lib/standard-suite.mjs`, and process/deadline handling is
`scripts/lib/test-runner.mjs`. Up to five groups run in parallel with captured
output. The manifest pins selected Go names, exact per-package Go counts, and
exact Jest/extension/self-test files and counts; update it deliberately when
adding or removing tests. The extension list is checked against a recursive
directory inventory, so additions fail as manifest drift too. Make and CI use
the same quoted `tests/**/*.test.js` discovery. Core packages use `go test -json`,
so interleaved events are attributed by `Package`. Nonzero exits, missing files,
empty manifests, selected or count-mismatched tests, and
incomplete Jest/TAP totals all fail. A shared deadline kills the process group,
with a bounded post-kill wait so surviving pipe holders cannot hang the runner.
Live child trees stay tracked until close and are killed on SIGINT, SIGTERM, and
parent exit (synchronous `taskkill` on Windows). Stdout/stderr capture is separate
and preserves both ends of long logs; output beyond 256 KiB on one stream fails
explicitly instead of validating truncated data.
`scripts/test-standard-runner.test.mjs` pins these contracts and runs in the
standard suite, `make test-scripts`, the full target, and CI.

The full target is `make check` plus the real-Chromium app and browser-extension
suites; its recipe waits for `check` before starting either suite, including
under parallel make. It needs a Chromium binary and takes several minutes. CI runs
`make test-standard-warmup` before the standard suite so cold test-binary
compilation and a cold jest transform cache (fresh runner, fresh `npm ci`)
do not make the budget flaky. The warm-up runs the manifest's `warmup`-flagged
groups once via `node scripts/test-standard.mjs --warmup`, ignoring results —
the timed run re-validates everything. The same warm-up target is available
for local cold caches; the budget still includes any compilation that remains.

## Live Event Stream (the app's change bus)

Every state change in the app is broadcast as a typed event over ONE
long-lived connection per page (the `/ws` websocket, owned by
`frontend/src/live.worker.js` with an in-module fallback in
`frontend/src/liveEvents.js`). The frontend never polls: components
subscribe through the typed bus in `liveEvents.js` for exactly the event
types they care about and refetch only what the event touches.

- **Event types** (server → client): `notes.changed` (with `reason` +
  `note_ids`; reasons include `created`/`updated`/`deleted`/`pin_changed`/
  `privacy_changed`/`title_generated`/`auto_tags_generated`/`subtasks_generated`/
  `plugin_action`/`attachment_uploaded`/`inline_upload_resolved`/
  `oauth_completed`), `jobs.changed` + `jobs.progress` (job lifecycle +
  progress, payload `job`), `plugin.progress` (payload `plugin_progress`,
  per-plugin live drain progress), `edit.sync`/`edit.body` (ephemeral edit
  presence/live typing), `device.*` (teleport/pairing, see the Device
  Channel section), `live.ready`/`live.resync` (connection control).
  **Presence identity binding**: `edit.sync` frames carry the device-store
  fingerprint (the same id `device.hello` registers); the server silently
  drops frames whose non-empty `device_id` does not match the connection's
  registered id (anti-spoofing, Device-frontend #16). `useNotesLiveSync`
  resolves that fingerprint async — until it lands, frames go out with an
  empty id, which the server relays. `edit.body` frames carry no id.
- **Reliability contract**: state-change events (`notes.changed`,
  `jobs.*`, `plugin.progress`) carry a global monotonic `seq`, assigned and
  retained in a bounded replay log in the hub (`internal/server/live.go`,
  4096 events / 8 MiB). On reconnect the server's `live.ready` carries its
  current `seq`; a client that has seen events sends
  `{"type":"replay_request","last_seq":N}` and gets exactly the missed
  events replayed. When the log can't reach back that far the server answers
  `live.resync` (carrying the current seq) and the client refetches
  everything — the fresh-page recovery. Ephemeral frames (edit presence,
  device traffic) are never sequenced or replayed (the device queue has its
  own persisted at-least-once redelivery).
- **Frontend bus** (`frontend/src/liveEvents.js`): typed subscriptions
  (`onNotesChanged`, `onJobChanged`, `onJobProgress`, `onPluginProgress`,
  `onDeviceMsg`, `onDeviceStatus`, `onDevicePresence`, `onEditSync`,
  `onEditBody`, `onLiveReady`, generic `subscribeEvents`/`onLiveEvent`),
  reactive status (`liveConnected`/`liveLatency`; `useLiveStatus` re-exports
  them under the historical `ws*` names), `sendLiveMessage` for client →
  server frames, and a **bounded in-page event log**: a subscriber created
  after an event landed passes `sinceSeq` (captured via `liveSeq()` before
  triggering an action) and the bus replays the missed events to it — the
  "job finished before the action POST resolved" race class is structurally
  closed, which is why the old HTTP fallback polls are gone.
- **No-polling policy**: if a component waits for something to finish, it
  subscribes to the event that announces the finish (job done, drain
  finished, `notes.changed`) and keeps at most a watchdog *timer* (never a
  network poll) to bound the spinner. Every mutation site must broadcast —
  `notifyNotesChanged`/`notifyJobEvent`/`broadcastPluginProgress` on the
  server; the mastodon OAuth callback (`oauth_completed`) is the canonical
  example of a server-side finish that replaced a frontend poll.
- Tests: `go test ./internal/server/ -run 'TestLive|TestReplay|TestMastodonOAuth'`
  (ready carries seq, exact replay, resync on gap, ephemeral exclusion,
  concurrent seq ordering) and `frontend/src/__tests__/liveEvents.test.js`
  (fallback connection, typed fan-out, dedupe, sinceSeq replay, resync
  resume, bounded log).

## Job System

All background work (embeddings, OCR/STT, LLM titles/tags/subtasks, RSS
refreshes, backups, media sweeps, plugin cron jobs) runs on the job system in
`internal/jobs` — see [docs/Jobs.md](docs/Jobs.md) for the full design:

- **Fast + multithreaded**: two worker lanes — `jobs.workers` normal workers
  plus a dedicated `jobs.fast_workers` pool that only serves
  `PriorityHigh` (interactive) jobs so they never queue behind bulk work;
  priority-ordered, atomically-claimed dequeue (single UPDATE…RETURNING) with
  per-definition `max_parallel` caps; instant event-driven worker wakeup
  (Enqueue/scheduler tick → notify channel) instead of the old 1 s poll.
- **Reliable**: automatic retries with exponential backoff + jitter
  (`next_run_at`), per-definition timeouts enforced by a watchdog that also
  clears lost claims, cron ticks that never pile up behind a slow run, context
  cancellation (user cancel / timeout / shutdown) into every task, exactly-once
  terminal transitions (guarded status writes in one transaction with the
  stats bump). Graceful shutdown REQUEUES interrupted runs (back to
  `planned`, claim cleared) instead of cancelling them, so one-shot runs
  (vss_index/OCR/STT/auto-tags) survive a restart; only user-initiated
  cancel finalizes as `cancelled` (audit: graceful shutdown used to drop
  in-flight runs forever).
- **Task contract**: `func(ctx context.Context, rt *jobs.RunContext)
  (string, error)` — rt carries DB, RunID, Payload, and a throttled
  `Progress(done, total, message)` reporter; notetype.CronJob (mirrored in
  jobs.CronJob) declares Priority/MaxParallel/Timeout/MaxRetries per job.
- **Observable**: `job_runs` store live progress
  (`progress_done/total/message`, heartbeat `progress_at`), duration, worker,
  and retry-due time; ws broadcasts `jobs.progress` (merged in-place by the
  UI) and `jobs.changed` (lifecycle). The `job_definition_stats` ledger
  (survives the 30 d run janitor, backfilled at migration) feeds
  `GET /jobs/stats` — worker/queue state, 24 h window, per-job success rate,
  avg/min/max duration, last result — rendered in Options.
- **API**: `GET /jobs`, `GET /jobs/stats`, `POST /jobs/:id/retry`,
  `POST /jobs/:id/cancel` (works on planned AND running runs).

## Configuration

Non-secret settings are read from a TOML config file (default `config.toml`);
the fully-documented template is `config.default.toml` (`config.container.toml`
holds container-appropriate defaults, baked into the Docker image). Every active
value in the template matches `DefaultConfig()`; optional examples are commented
out, and `TestDefaultTemplateMatchesBuiltInDefaults` fails on drift. Each
binary's `main` takes a `-config <path>` flag and falls back to built-in
defaults if the file is absent.

Key sections (see `config.default.toml` for all fields):

| Section / field | Former env var | Purpose |
|---|---|---|
| `[database] path` | `DB_PATH` | SQLite database path |
| `[database] vec_ext_path` | `VEC_EXT_PATH` | Directory containing `vec0.so` (auto-detected: CWD `lib/`, then executable-dir `lib/`) |
| `[database] vec_ext_allow_unpinned` | `MENTIS_DB_VEC_EXT_ALLOW_UNPINNED` | Opt out of the pinned-sha256 verification of `vec0.so` (default false = refuse mismatches) |
| `[server] trusted_proxies` | `MENTIS_TRUSTED_PROXIES` | Reverse proxies (IPs/CIDRs) allowed to speak for clients via `X-Forwarded-For` for throttle keying (empty = ignore the header) |
| `[backup] accept_legacy_v1` | `MENTIS_BACKUP_ACCEPT_LEGACY_V1` | Restore legacy MEB1 v1 backup objects (default true, with a loud warning; false refuses v1 entirely) |
| `[server] addr` | `ADDR` | HTTP listen address |
| `[server] public_base_url` | `PUBLIC_BASE_URL` | Public origin for cookie/CSRF/WebAuthn |
| `[server] max_upload_bytes` / `max_inline_upload_bytes` / `max_json_body_bytes` | `MAX_*` | Request/body size limits |
| `[server] tls_cert_file` / `tls_key_file` | `TLS_CERT_FILE` / `TLS_KEY_FILE` | TLS cert/key for HTTPS |
| `[auth] webauthn_rpid` / `webauthn_rp_origins` | `WEBAUTHN_RPID` / `WEBAUTHN_RP_ORIGINS` | WebAuthn RP identity/origins |
| `[llm] base_url` | `LOCALAI_BASE_URL` | LLM/embedding backend base URL |
| `[llm] embedding_model` | `LOCALAI_EMBEDDING_MODEL` | Embedding model |
| `[llm] embedding_max_chars` | `LOCALAI_EMBEDDING_MAX_CHARS` | Max runes per embedding request |
| `[llm] tls_insecure` | `LOCALAI_TLS_INSECURE` | Skip TLS verification for the LLM backend |
| `[llm] request_timeout_sec` | — | Hard per-request cap for every embedding/chat/OCR/STT call (default 600); bounds a wedged backend so workers and the job watchdog always recover |
| `[llm] ocr_dedicated_model` / `stt_dedicated_model` | `LLM_OCR_MODEL` / `LLM_STT_MODEL` | Dedicated OCR/STT models |
| `[llm.tiers.<name>] model` / `base_url` | `LLM_TIER_<NAME>_MODEL` / `_BASE_URL` | Per-tier model / base URL |
| `[llm.features.<name>] tier` | `LLM_FEATURE_<NAME>_TIER` | Feature→tier binding |
| `[media] cache_dir` | `MEDIA_CACHE_DIR` | Local file cache directory |
| `[media] endpoints` | `MEDIA_S3_ENDPOINTS` | S3 endpoint definitions (id/bucket/region/endpoint/force_path_style) |
| `[jobs] workers` / `fast_workers` | `JOB_WORKERS` | Normal job workers / dedicated fast-lane workers for high-priority (interactive) jobs — see docs/Jobs.md |
| `[recipe] category_workers` | `RECIPE_CATEGORY_WORKERS` | Recipe-category classification workers |
| `[printer] device` / `usb_id` / `codepage` / etc. | `THERMAL_PRINTER_*` | Thermal printer settings |
| `[mcp] disabled` | — | `true` makes the MCP endpoint return 404 |
| `[mcp] proxy_url` / `proxy_max_concurrency` | — | Outbound tunnel to the public MCP relay proxy (empty = off) / relayed requests in flight (default 8) |

### Secrets (stay in the environment)

| Variable | Purpose |
|---|---|
| `BACKUP_ENCRYPTION_KEY` | hex-encoded 64-char AES-256 key for encrypted backups |
| `MEDIA_S3_<ID>_ACCESS_KEY_ID` / `MEDIA_S3_<ID>_SECRET_ACCESS_KEY` | Per-endpoint S3 API keys |
| `INGEST_TOKEN` | shared bearer token for `/ingest/audio`, `/ingest/handwritten`, and `/ingest/web` (browser clipper) |
| `MCP_TOKEN` | static bearer token for the `/mcp` MCP endpoint (also accepts session tokens) |
| `MCP_TUNNEL_TOKEN` | bearer token for the outbound MCP proxy tunnel (optional: when unset, one is auto-generated and stored in the DB `secrets` table as `mcp_tunnel_token`; see docs/MCPProxy.md) |

`LOCALAI_BASE_URL`, `LLM_TIER_*_BASE_URL`, and `MEDIA_S3_ENDPOINTS` are **not**
env vars anymore — base URLs moved to `config.toml` `[llm]`/`[llm.tiers]`, and
S3 endpoint definitions moved to `[media] endpoints` (keys stay env).

## Key Quirks

**Vector extension loading**: `db.Open()` loads the `sqlite-vec` loadable
extension (`vec0`) when available and gracefully falls back to standard
SQLite otherwise. Discovery is restricted to the configured `vec_ext_path`,
the working directory's `lib/` subdir, and the executable's directory
`lib/` subdir (test binaries also find the module root's `lib/` via
go.mod) — the pre-hardening walk up to the filesystem root was removed
(audit: a writable ancestor could choose the native binary). Every load is
verified against the pinned sha256 (`pinnedVec0SHA256` in
`internal/db/db.go`, same digest CI checks); a mismatch refuses the load
unless `[database] vec_ext_allow_unpinned = true` /
`MENTIS_DB_VEC_EXT_ALLOW_UNPINNED=1`. When updating `lib/vec0.so`, update
the constant and the CI pin together. Tests that require vector search auto-skip with
`t.Skip(...)` when the extension is unavailable — this is intentional,
not a bug. `lib/vec0.so` is **committed to the repo** (sqlite-vec,
MIT OR Apache-2.0, attribution in `lib/vec0.LICENSE`), so fresh clones
and **CI runners have the extension** and exercise the VSS path of every
feature (the vector tests do not skip there). Handlers and tests must
still stay environment-independent for extension-less environments:
Rules of the road:
- anything touching a `vss_*` virtual table must first check
  `s.db.VSSAvailable()`: maintenance endpoints that are *only* about
  embeddings return 503 (`handleReindexNotes`,
  `handleDeleteSearchLeftovers`); endpoints with a VSS-independent core
  (reindex STT/OCR: re-queue missing/errored transcriptions) drop the
  vss join and the embedding arm of their query instead of 500ing with
  "no such table" (see `handleReindexSTT`).
- the `_system` embedding jobs (`vss_index`, `sync_ocr_embedding`,
  `sync_stt_embedding`) are ONLY registered when the embedding client
  AND VSS are available (`registerJobs` in server.go) — their enqueue
  helpers (`tasks.go`) must skip silently under the same conditions or
  every note save logs a "definition not found" error on VSS-less
  servers.

**sqlite-vec embedding refreshes**: in this app, vector rows are refreshed conservatively with `DELETE` then `INSERT`:
```sql
DELETE FROM vss_notes WHERE rowid = ?;
INSERT INTO vss_notes(rowid, body_embedding) VALUES (?, ?);
```

**WebAuthn**: RPID is derived from `[server] public_base_url`, with origins locked to the public origin (plus any `[auth] webauthn_rp_origins`). By default this is `localhost` on `http://localhost:8080` and `https://localhost:8080`. Changing the host/port is done via `config.toml`. go-webauthn v0.18+ validates the RP ID as a domain string: when the derived/configured RP ID is invalid (e.g. the `public_base_url` host is an IP literal), the server disables passkeys at boot (loud log line; all four `/webauthn/*` endpoints answer 503 with an explanatory error) instead of exiting — password auth is unaffected. Pinned by `TestWebAuthnDisabledServerKeepsServing` + the two `TestNewWebAuthn*RPID*` rapid properties in `internal/server/webauthn_test.go`.

**DATETIME columns arrive as `time.Time`**: the SQLite driver (mattn) converts columns declared `DATETIME`/`TIMESTAMP` to `time.Time` on scan. Scan them into `*time.Time`, never into a string — a string scan round-trips through `RFC3339Nano`, which trims trailing-zero milliseconds (`".860Z"` → `".86Z"`), so strict-layout parses or string equality flake on ~1 run in 10. The stored text is always the writer's exact fixed `.000Z` format; SQL-side comparisons (`next_retry_at <= ?`) are unaffected.

**Embedding dimension**: 2560. The mock embedder in tests uses 2560 — keep them in sync with whichever embedding model you use.

**Auth**: Password-based (Argon2id, stored in `auth` table; legacy SHA-512 hashes verify and upgrade in-place after successful login) + WebAuthn passkeys. Sessions last 24 hours. `initAdminPassword()` runs at server startup. The app is **single-account**: boot refuses any database carrying non-`admin` `auth` rows (`db.NonAdminAccounts`, L-22) because the live hub's broadcast/replay log and the device registry are account-blind by design.

**Static serving**: Go server serves `FrontEndDist/` as an SPA (falls back to `index.html` for unknown paths). Must `npm run build` to reflect frontend changes in production mode.

## Device Channel & Teleport

Same-user device-to-device channel over the existing `/ws` websocket relay, with
app-layer E2E encryption (ECDH P-256 + AES-GCM-256 via WebCrypto; no WebRTC).
Only teleport traffic is encrypted — `edit.sync`/`edit.body` stay plaintext.

Wire protocol (the server stores/relays opaque ciphertext, never parses it):

- `device.hello` — client announces its device id (fingerprint of its ECDH public
  key); the server registers it per user, **persists it in the `device_registry`
  table** (device id → username, so the same-user guard holds while a target is
  offline), broadcasts `device.online` to the user's other connections (with the
  target's pending-queue count), and **returns the current same-user registry
  to the announcer as `device.online` snapshots** — presence sync, so a device
  that reloaded or just paired learns who is online without waiting for their
  next announcement. A hello also **drains the device's pending queue** (below).
  `device.offline` (with the queued count) is broadcast on disconnect.
- `device.msg` — `{ to_device_id, from_device_id, channel, data,
  client_msg_id? }` unicast relay. `channel: "teleport"` is **queued offline**:
  the frame is persisted in the `device_queue` table (FIFO by rowid, opaque
  payload, per-row TTL) and drained to the target's registered connection —
  now or at its next hello. The sender receives a `device.status` frame per
  message: `delivered` (handed to a live target connection), `queued` (target
  offline; delivered on its next hello, expires after the TTL), or `refused`
  (unknown device / cross-user target / per-device cap exceeded / live-only
  channel with an offline target). Unknown and cross-user targets share one
  refusal (no oracle for other accounts' device ids). Every delivered frame
  carries its `queue_id`.
- `device.ack` — `{ queue_id }`: the receiver confirms a delivered frame; the
  row is deleted (guarded by the acking connection's username + device id).
  Unacked rows are **redelivered on the next reconnect** (at-least-once; the
  frontend reassembly is idempotent — chunks key by `(transfer_id, seq)`,
  completed transfers are deduped). A connection that dies mid-drain therefore
  loses nothing.
- `channel: "pairing"` — plaintext JSON (public data only), the mutual-consent
  handshake: `pair.request` (signed with ECDSA-SHA-256 over `{v,name,id,pub}`,
  proving the sender holds the advertised key) → the target shows a confirmation
  prompt → `pair.response` `{accepted:true|false}` (accept is signed; decline and
  requester cancel carry no identity claim). On accept BOTH sides persist each
  other as peers — one confirmation connects both directions. **Pairing is
  live-only (never queued)**: an offline target is an immediate `refused`, so
  the requester fails fast instead of waiting out the 60 s timeout; the request
  itself awaits the relay's `delivered` confirmation. A re-request from an
  already-paired peer is auto-accepted without a prompt (recovers one-sided
  pairings). Forged requests (id≠fingerprint(pub), spoofed `from_device_id`,
  bad signature) are ignored; a response that does not authenticate as the
  exact requested device is rejected. Inbound `device.msg` is handled by
  the device channel's own bus subscription (teleport.js subscribes at
  module load via `onDeviceMsg` — it is part of the app shell) so
  confirmations work from any view.
- `channel: "teleport"` — E2E-encrypted frames, only accepted from paired
  peers; see below.

Queue mechanics (`internal/server/live_device_queue.go`):

- **All** teleport traffic flows through the queue (one FIFO, no
  direct-path/queued-path interleaving). Drains are serialized per target
  device by a per-device lock and apply real backpressure: a slow target
  blocks its drain goroutine (never overflows or evicts), a dead target stops
  the drain and leaves rows pending. Per-connection delivery watermarks
  prevent double-delivery within one connection while still re-delivering
  everything unacked to a fresh connection.
- Config (`[device]` in `config.toml`): `queue_ttl_minutes` (default 15),
  `queue_max_messages` (256) and `queue_max_bytes` (32 MiB) per target device;
  a janitor sweeps expired rows (started by `Server.Start`). The queue is
  persisted, so messages survive server restarts — and restores: it lives in
  the encrypted DB.
- `GET /devices` — the session user's registry: `[{device_id, online,
  last_seen_at, queued, queued_bytes}]` (presence + pending-queue footprint).

Key files:

```
internal/server/live.go            — relay: registerDevice (+registry+drain),
                                     handleDeviceMsg, drainDevice, acks,
                                     device.status, writeLoop stop-channel
internal/server/live_device_queue.go — deviceQueue store (enqueue w/ caps+TTL,
                                     pending, ack, sweep, registry) + GET /devices
internal/server/live_device_test.go — routing + presence tests (legacy nil-queue hub)
internal/server/live_device_queue_test.go — offline queue, at-least-once
                                     redelivery, FIFO, TTL, caps, cross-user,
                                     pairing live-only, /devices, restart
frontend/src/device/crypto.js      — WebCrypto primitives (ECDH P-256, AES-GCM-256,
                                     fingerprint, ECDSA sign/verify for pairing)
frontend/src/device/store.js       — persisted device identity (IndexedDB,
                                     non-extractable CryptoKeys; legacy
                                     localStorage JWK migrated on first run)
                                     + peers (localStorage, public data only)
frontend/src/device/pairing.js     — share payloads (paste code / QR via `qrcode` + `jsqr`)
frontend/src/device/teleport.js    — pairing handshake state + the "DataChannel":
                                     chunked encrypted send/receive; per-chunk
                                     device.status correlation, queue acks,
                                     completed-transfer dedup; module-level
                                     inbox (completed transfers are stored
                                     there and acked only after storage, so
                                     items sent while the teleport modal is
                                     closed are delivered when it opens —
                                     audit M-9)
frontend/src/components/PairRequestModal.vue — global confirmation prompt
frontend/src/components/DeviceTeleportModal.vue — global teleport UI (paired
                                     devices with online/queued badges, send to
                                     online AND offline peers, inbox), opened
                                     from the app title (NotesView sidebar header)
frontend/src/device/__tests__/crypto.test.js — key symmetry, round-trip, tamper,
                                     signature round-trip
frontend/src/device/__tests__/pairing.test.js — handshake: accept/decline/cancel,
                                     forged-request rejection, timeouts, self-pair,
                                     re-pair auto-accept, refused fast-fail
frontend/src/device/__tests__/teleport-queue.test.js — send/status correlation,
                                     queue acks, redelivery dedup, resume
frontend/src/views/OptionsView.vue — "Devices &amp; Teleport" section (pairing
                                     only: this device, pair by code/QR)
frontend/src/liveEvents.js         — the live event bus: announces
                                     `device.hello` on every (re)connect and
                                     fans `device.msg` / `device.status` /
                                     presence frames to the subscribers
                                     (teleport.js, DeviceTeleportModal)
```

Design notes:

- The browser is the device: one ECDH keypair per browser profile, shared
  across tabs; last connection wins in the server registry. Since the
  device-key hardening (audit L-14/L-11) the private keys live in IndexedDB
  as non-extractable `CryptoKey`s (`mentis-device-identity` DB); a legacy
  extractable JWK in localStorage (`mentis.device.key`) is migrated
  (imported non-extractable, then removed) on first run. Only public data
  (peer list, display name) stays in localStorage. The device id is the
  RFC 7638 JWK thumbprint (SHA-256 over the canonical {crv,kty,x,y} JSON) —
  note this changed all existing device ids, so pre-hardening pairings must
  be re-created. Teleport targets the browser, not the tab.
- The same P-256 key material serves ECDH (key agreement) and ECDSA (pairing
  identity) via separate algorithm imports; `key_ops` is stripped from JWKs
  before the ECDSA import, which WebCrypto rejects otherwise.
- Pairing is mutual-consent: scanning a code only sends a signed request; the
  target must confirm. The shared AES session key is derived locally (ECDH is
  commutative) and never crosses the wire. Requests time out after 60 s on the
  requester side; a dead relay (no `device.status`) fails the pending pairing
  after 15 s.
- Chunks are 256 KiB plaintext (~341 KiB base64 in the relay message, well under
  the 4 MiB `wsMaxMessageSize`). Each chunk `await`s its relay `device.status`
  (strict FIFO + backpressure against the server-side caps; a full queue
  refuses mid-transfer with an honest error). Incomplete transfers are swept
  after 20 min — longer than the queue TTL (15 min) so a transfer interrupted
  by a target-offline gap resumes from the queue when the target returns; the
  completion check requires full `[0, total)` coverage.
- The send UI works for offline peers too: chunks report `queued`, and the modal
  shows "delivers when the device reconnects (within ~15 min)" plus a
  queued-count badge from the presence frames.
- The teleport UI (paired-devices list, send, inbox) lives in a global modal
  opened by clicking the app title (NotesView sidebar); pairing lives in
  Options → Devices &amp; Teleport. The modal re-announces `device.hello` on
  open (presence sync + queue drain) and registers the incoming/progress
  handlers only while open — items sent while it is closed are stored in
  teleport.js's module-level inbox and shown when the modal opens (audit
  M-9 fix; the queue row is acked only after the item is safely stored).
  Pairing confirmations are global (modal lives in App.vue).

## Encrypted Backups

AES-256-GCM encrypted database backups to S3, with automated retention (max 3/day for 7d, 1/week for 3m, 1/month for 5y). New objects use the streaming `MEB1` version 2 format: bounded-memory chunks plus an authenticated final chunk-count marker that rejects strict-prefix truncation and trailing data. Single-chunk version 1 streams and legacy one-shot objects (≤512 MiB) remain restorable **with a loud warning** (v1 truncation at a chunk boundary is undetectable); multi-chunk v1 streams are refused and ambiguous header-only v1 payloads are rejected. `[backup] accept_legacy_v1 = false` (or `MENTIS_BACKUP_ACCEPT_LEGACY_V1=0`) refuses v1 entirely. The restore CLI additionally verifies object identity: the timestamp embedded in the requested key must match the bundle's `created_at` (±1 h), so a malicious endpoint cannot silently substitute an older object (audit M-10 detection half; full AAD key-binding needs a v3 format). Restore runs SQLite `PRAGMA integrity_check` plus a semantic gate before atomic installation: all triggers/views are dropped (migrations rebuild them at next boot), `sessions`/`webauthn_credentials`/`secrets`/`note_outbox`/`upload_sessions`/`auth`/`device_queue`/`device_registry` are wiped, and non-terminal `job_runs` rows are deleted — a restore is data-only (wiping `auth` means the next boot requires `MENTIS_INITIAL_PASSWORD`). Media uploads happen only after the gate passes. Full documentation: [`docs/Backups.md`](docs/Backups.md).

Key files:

```
internal/backup/crypto.go     — AES-256-GCM one-shot + MEB1 v1/v2 streaming crypto
internal/backup/backup.go     — Service orchestrator (snapshot + encrypt + upload, retention purge)
internal/backup/bundle.go     — streaming tar bundle, restore, media hashes, atomic output
internal/backup/stream.go     — context-aware streaming readers/writers/copies
internal/backup/retention.go  — Retention policy classification and purge logic
cmd/restore/main.go           — CLI tool (download + decrypt → output file)
```

## Testing Conventions

- DB tests use `db.Open(t.TempDir()+"/test.db")` — real SQLite on temp files
- Server tests use `db.OpenInMemory()` with a `mockEmbedder` (deterministic, no LocalAI needed)
- `newTestServer(t)` — basic server with no embedder (nil)
- `newTestServerWithEmbedder(t)` — server with mock embedder + VSS (skips if VSS unavailable)
- `createTestSession(t, s)` — sets admin password "testpass" and returns a session token

## Database Schema Notes

- `notes`: id, title, parent_id, created_at, pinned, type, high_private — **no body/updated_at columns** (migrated out)
- `updates`: id, note_id, body, created_at — append-only history
- `upload_sessions.file_id`: nullable FK to `files(id)`; chunked media creation links it once in the same transaction as the file/ref, before replica I/O. Deletion/cancellation accepts this link or the legacy `finish_result.file.id` JSON. Startup recovery verifies readability and can re-encrypt `assembled` with the stored key/nonce to resume the same file after hash verification; it never creates a duplicate. An unreadable deferred row returns to `uploading` with its link/chunks preserved for client retry, while terminal rows expire normally. Inline ref reconciliation runs under `BEGIN IMMEDIATE` and uses the latest committed `updates.body` (the caller's body is only a fallback when no revision exists), so stale retries cannot overwrite newer refs.
- `vss_notes`: rowid (= notes.id), body_embedding (JSON float array, 2560-dim)
- `auth`: id, username, password_hash (Argon2id; legacy SHA-512 hex upgrades on login)
- `sessions`: token, username, expires_at
- `secrets`: key, value — machine-generated credentials (auto-generated MCP tunnel token lives here as `mcp_tunnel_token`)
- DB opened with `_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000&_secure_delete=on&_txlock=immediate`.
  `txlock=immediate` makes every `sql.Tx` begin with BEGIN IMMEDIATE: the
  write lock is acquired up front (waiting out the busy timeout) instead of
  at the first write. A deferred read→write upgrade in WAL mode fails with
  SQLITE_BUSY_SNAPSHOT ("database is locked") when another connection
  committed in between, and busy_timeout cannot retry snapshot conflicts —
  this was a probabilistic 500 flake on first saves after note creation
  (found by the e2e suite). Transactions are short and DB-only, so the
  earlier lock acquisition serializes nothing new.
