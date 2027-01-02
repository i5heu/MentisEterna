# RSS Reader — Design & Implementation Plan

An `rss` note type ("RSS Reader") for MentisEterna. **Everything lives in one
note**: the feed list in its config, the ban words / penalty points in its
body, the merged article timeline in its view — except the classification
prompt, which stays **in its own note** (`rss_prompt`), resolved from the
hierarchy. Articles are fetched into fast plugin tables; an explicit
"Save as Note" promotes keepers into real child notes.

## Product decisions (settled with user)

| Decision | Choice |
|---|---|
| Shape | **One note = the whole reader.** Feeds + settings in its config, rules (ban words / penalties / point weights) in its **own body** (user-written lines, parsed by the plugin — the plugin reads bodies like `recipe`/`print` do, never writes to them), articles in plugin tables under the note. |
| Prompt | The only exception: evaluation prompt lives in a separate **`rss_prompt` note** whose body (latest `updates` row) is the system prompt. Resolved from the hierarchy: nearest `rss_prompt` in the note's subtree, then siblings, then up the ancestor chain (nearest wins). None found ⇒ built-in default prompt (the significance-evaluation prompt). |
| LLM evaluation | Output is **structured JSON**: `evaluationReflectionParagraph`, significance (0.0–1.0), negativity (0.0/0.5/1.0), personalRelevance (0.0–1.0), four humans-affected counts (millions), tags; we add contract framing + validation + one retry. |
| Points | Each evaluated article gets **points 0–10**: `10 × (wSig·significance + wRel·relevance + wPos·(1−negativity) + wHum·humansTerm) − rule penalties`. Weights and the `min_points` reject floor are body rules; the timeline's default sort is **unread first, ranked by points** (read items sink). |
| Ban words / penalties | Matching article → rejected bucket, hidden behind a "show rejected" toggle; never silently destroyed. Penalty points accumulate and subtract from points; ≥ threshold ⇒ rejected (threshold 0 = disabled). Evaluated items below `min_points` (default 2.0; 0 = off) ⇒ rejected — only applies to items whose classification actually carried evaluation data. |
| Article storage | Plugin tables, not auto-notes. "Save as Note" creates a real child note (with embeddings) under the RSS note — ingest-pipeline pattern. |
| Scoring model (v2) | **Implemented — see §15.** Articles can be judged by the **Jev decision model** (TypeSafe AI) through a nested Jev block in the llm_inferencer note (body rule `judge: auto|jev|llm`); dimension values are expected values over Jev's calibrated probabilities; user-defined `formula:` expressions; optional `tag:` vocabulary judged as noul questions; the LLM classifier remains as the fallback path. |

Out of scope for v1 in the last section.

---

## 1. Note types and hierarchy

Two note types, one Go package `pkg/notetype/rss`:

```
🗒️ My Reader (type: rss)          ← the entire RSS subsystem in ONE note
│   config: feeds[], interval, thresholds, caps…
│   body:   ban words / penalty lines (user-typed, parsed read-only)
│   view:   merged timeline + per-feed status
├── 🧠 Prompt (type: rss_prompt)  ← body = evaluation prompt (the exception)
└── 📄 saved article (type: standard, created by "Save as Note")
```

- `rss` — the reader. `HasConfig` (feeds + numeric settings), `HasView`
  (merged timeline), `HasActions`. Note title = reader name.
- `rss_prompt` — marker type. No config/view/actions; renders through the
  standard body textarea. Body = evaluation prompt.

**Prompt resolution** (`scope.go`) — for an `rss` note:

1. its own descendants (BFS by `parent_id`),
2. siblings (parent's children),
3. uncles, … up the ancestor chain — **nearest** `rss_prompt` wins.

Multiple at the same level → lowest note id wins + warning surfaced in the
view. None → built-in default prompt, flagged in the UI ("add an RSS Prompt
note"). Scope resolves live per refresh/view — moving the prompt note or the
reader instantly rebinds. One `rss_prompt` above several readers can serve
them all.

Deleting the reader note cascades its feed rows and items (`ct_rss_feeds` /
`ct_rss_items` FKs → `ON DELETE CASCADE`). Deleting the prompt note reverts
the reader to the default prompt at next refresh.

## 2. Architecture

```
pkg/notetype/rss/
├── rss.go        — 2 manifests + registration (rss, rss_prompt), InitSchema (DDL)
├── config.go     — config payload struct + validation
├── scope.go      — prompt resolution (nearest rss_prompt in hierarchy)
├── feed.go       — RSS 2.0 / Atom 1.0 parsing (stdlib encoding/xml + charset)
├── fetch.go      — polite HTTP fetch: conditional GET, timeouts, size caps, SSRF guard
├── extract.go    — full-content extractor (golang.org/x/net/html, readability-lite)
├── rules.go      — body rules parser (ban / penalty / threshold) + scoring
├── classify.go   — LLM classification: prompt loading, JSON contract, retry, test seam
├── refresh.go    — per-note refresh orchestration: dedup, rules, retention, summaries
├── jobs.go       — cron task refresh_feeds + ad-hoc task refresh_feeds_now
└── actions.go    — HandleAction dispatch
```

Data flow:

```
cron @every 15m ──▶ refresh_feeds(db)
                     │ for each rss note (per-feed interval check)
                     ▼
        resolve prompt (scope.go) + parse rules (body lines)
                     ▼
            fetch feeds (etags, 304 skip) ─▶ parse ─▶ dedup by (feed, item_key)
                     │                                        │
                     │                          feed content missing/short?
                     ▼                                        ▼
            rules scoring ◀──────────────── full-content fetch + extract
                     │
                     ▼
            insert items (state=new, classify + summary pending)
                     ▼
            evaluate batch (≤25/batch, drains queue, prompt from scope) ─▶ llm.NewRSSClassifierClient
                     ▼
            summarize batch (≤25/batch, drains its own queue, built-in prompt) ─▶ llm.NewRSSSummarizerClient
                     ├─▶ per-item plugin.progress ws events, {stage: evaluate|summarize} (ProgressReporter) ─▶ reader progress bar
                     └─▶ job result summary (JobQueue + ws broadcast)
```

## 3. Data model (InitSchema DDL)

```sql
CREATE TABLE IF NOT EXISTS ct_rss_config (
    note_id            INTEGER PRIMARY KEY,
    interval_minutes   INTEGER NOT NULL DEFAULT 60,
    auto_classify      INTEGER NOT NULL DEFAULT 1,
    fetch_full_content INTEGER NOT NULL DEFAULT 1,
    max_items_per_feed INTEGER NOT NULL DEFAULT 100,
    retention_days     INTEGER NOT NULL DEFAULT 90,
    reject_threshold   REAL    NOT NULL DEFAULT 5,   -- 0 = score-rejection disabled
    FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS ct_rss_feeds (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    note_id       INTEGER NOT NULL,
    url           TEXT    NOT NULL,
    name          TEXT    NOT NULL DEFAULT '',       -- '' → feed's own <title>
    enabled       INTEGER NOT NULL DEFAULT 1,
    etag          TEXT    NOT NULL DEFAULT '',
    last_modified TEXT    NOT NULL DEFAULT '',
    last_fetch_at TEXT,
    last_status   TEXT    NOT NULL DEFAULT '',      -- ok | not_modified | error
    last_error    TEXT    NOT NULL DEFAULT '',
    FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE,
    UNIQUE(note_id, url)
);

CREATE TABLE IF NOT EXISTS ct_rss_items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_id         INTEGER NOT NULL,
    item_key        TEXT    NOT NULL,             -- guid / atom:id; fallback hash(link|title|date)
    title           TEXT    NOT NULL,
    url             TEXT    NOT NULL DEFAULT '',
    author          TEXT    NOT NULL DEFAULT '',
    published_at    TEXT    NOT NULL DEFAULT '',  -- normalized UTC, '' if unknown
    fetched_at      TEXT    NOT NULL,
    prompt_note_id  INTEGER NOT NULL DEFAULT 0,  -- scope snapshot used for classification
    feed_content    TEXT    NOT NULL DEFAULT '',  -- raw RSS-provided content/description
    full_content    TEXT    NOT NULL DEFAULT '',  -- extracted page text
    full_status     TEXT    NOT NULL DEFAULT 'none', -- none|fetched|failed|too_big
    category        TEXT    NOT NULL DEFAULT '',  -- legacy (pre-evaluation prompts only)
    summary         TEXT    NOT NULL DEFAULT '',  -- legacy column; DISCARDED by the
                                                   -- pipeline (summary_json is the only summary)
    tags_json       TEXT    NOT NULL DEFAULT '[]',
    quality         INTEGER NOT NULL DEFAULT 0,   -- legacy (pre-evaluation prompts only)
    significance    REAL    NOT NULL DEFAULT 0,   -- LLM evaluation 0..1
    negativity      REAL    NOT NULL DEFAULT 0,   -- 0 positive .. 1 negative
    personal_relevance REAL NOT NULL DEFAULT 0,  -- 0..1
    affected_now_direct   REAL NOT NULL DEFAULT 0, -- millions
    affected_now_indirect REAL NOT NULL DEFAULT 0,
    affected_future_direct REAL NOT NULL DEFAULT 0,
    affected_future_indirect REAL NOT NULL DEFAULT 0,
    reflection      TEXT    NOT NULL DEFAULT '',  -- evaluationReflectionParagraph
    points          REAL    NOT NULL DEFAULT 0,   -- computed 0..10
    evaluated       INTEGER NOT NULL DEFAULT 0,   -- classification carried evaluation data
    summary_json    TEXT    NOT NULL DEFAULT '',   -- telegraph F/O/Q digest {"what_changed":[…],"why":[…],"implications":[…]}
    summary_status  TEXT    NOT NULL DEFAULT '',   -- ''|pending|done|error|disabled
    summary_error   TEXT    NOT NULL DEFAULT '',
    classify_status TEXT    NOT NULL DEFAULT 'pending', -- pending|done|error|disabled
    classify_error  TEXT    NOT NULL DEFAULT '',
    penalty_score   REAL    NOT NULL DEFAULT 0,
    penalty_json    TEXT    NOT NULL DEFAULT '[]', -- [{"phrase","points","occurrences"}]
    banned          INTEGER NOT NULL DEFAULT 0,  -- any ban word matched
    state           TEXT    NOT NULL DEFAULT 'new', -- new|read|starred|rejected (user reject)
    saved_note_id   INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY(feed_id) REFERENCES ct_rss_feeds(id) ON DELETE CASCADE,
    UNIQUE(feed_id, item_key)
);
CREATE INDEX IF NOT EXISTS idx_ct_rss_items_feed  ON ct_rss_items(feed_id, published_at DESC);
CREATE INDEX IF NOT EXISTS idx_ct_rss_items_state ON ct_rss_items(state, fetched_at DESC);
```

No tables for prompt notes — bodies read live from `updates`. Item content is
truncated to 200 KB. `prompt_note_id` snapshots which prompt classified the
item (audit + "summary came from prompt X" in the UI).

The ten evaluation columns and the three summarizer columns are additive;
databases created before them are upgraded on plugin startup by
`ensureItemColumns` (PRAGMA table_info + `ALTER TABLE ADD COLUMN` per missing
column). Rows that predate the summarizer get `summary_status ''` — a plain
refresh never auto-summarizes them (no surprise bulk LLM cost after the
upgrade); the explicit **Summarize missing** action queues exactly those.

**Rejected** is computed: `banned=1 OR penalty_score >= threshold (0=off) OR
state='rejected' OR (evaluated=1 AND min_points > 0 AND points < min_points)`.

### 3a. Batch jobs table (Mistral Batch API mode — see §8a)

```sql
CREATE TABLE IF NOT EXISTS ct_rss_batch_jobs (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id         TEXT    NOT NULL UNIQUE,       -- remote /v1/batch/jobs id
    note_id        INTEGER NOT NULL,              -- the reader note
    kind           TEXT    NOT NULL,              -- 'classify' | 'summarize'
    model          TEXT    NOT NULL DEFAULT '',   -- display only
    status         TEXT    NOT NULL DEFAULT 'submitted', -- last polled remote status
    prompt_note_id INTEGER NOT NULL DEFAULT 0,    -- prompt note stamped through to the apply
    created_at     TEXT    NOT NULL,              -- submission time; age limit 25 h
    FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
);
```

Row presence = in flight; applied/failed jobs delete their row. Items in
flight carry `classify_status`/`summary_status` = `'queued'` (new status
values, invisible to the pending selectors).

## 4. Config contract (round-trips Validate/Save/Load)

```json
{
  "feeds": [
    {"url": "https://example.com/feed.xml", "name": "Example", "enabled": true}
  ],
  "interval_minutes": 60,
  "auto_classify": true,
  "fetch_full_content": true,
  "max_items_per_feed": 100,
  "retention_days": 90,
  "reject_threshold": 5
}
```

Validation (`config.go`):
- feed URLs: `http`/`https` scheme only, valid, de-duplicated, ≤ 50 per note
- `interval_minutes`: 15–10080 · `max_items_per_feed`: 10–1000 ·
  `retention_days`: 7–3650 · `reject_threshold`: 0–100
- SaveConfig: settings into `ct_rss_config`; feeds rewritten DELETE + INSERT,
  preserving `etag`/`last_modified`/`last_fetch_at` by URL match (plugin
  convention: never `INSERT OR REPLACE` under FKs)

`rss_prompt` has `HasConfig=false` — nothing to persist.

The settings carry one more field: `use_batch` (bool, default **true**) —
routes the two LLM passes through the Mistral Batch API when the usage is
bound to the Mistral provider (§8a). The column is backfilled onto existing
`ct_rss_config` rows by `ensureConfigColumns` (ALTER TABLE ADD COLUMN,
default 1 = on).

## 5. Prompt convention (LLM evaluation)

The body of the resolved `rss_prompt` note is the evaluation instruction,
sent as the system message. The classifier appends a fixed binding output
contract (analysis text may precede the JSON — the default prompt opens
with a reasoning checklist — but the reply must END with exactly one JSON
object in this shape):

```
{"evaluationReflectionParagraph": "<string; minimum one sentence explanation>",
 "potentialFutureDirectlyAffectedHumansInMillions": <float; 0.0 if unknown>,
 "potentialFutureIndirectlyAffectedHumansInMillions": <float; 0.0 if unknown>,
 "alreadyDirectlyAffectedHumansInMillions": <float; 0.0 if unknown>,
 "alreadyIndirectlyAffectedHumansInMillions": <float; 0.0 if unknown>,
 "significance": <float; between 0.0 and 1.0>,
 "negativity": <float; 0.0 = positive, 0.5 = neutral, 1.0 = negative>,
 "personalRelevance": <float; between 0.0 and 1.0, per personal context>,
 "tags": [up to 10 string tags]}
```

- **Built-in default prompt** = the significance-evaluation prompt: a neutral
  system assessing an article's impact on humanity on a fixed 0.0–1.0 scale
  (per-level definitions and examples embedded), event negativity
  (0.0 positive / 0.5 neutral / 1.0 negative), personal relevance for
  Germany/EU + cloud/distributed-systems interests, four humans-affected
  estimates (already/potential-future × direct/indirect, in millions), a
  reflection paragraph, and up to 10 tags. Replaces the old
  category/summary/quality contract (the request-shape keys survive for
  custom prompts: `category`, `summary`, `quality` are still parsed when a
  prompt emits them; missing legacy fields default to empty).
- No prompt note in scope ⇒ the built-in default applies — works out of the
  box; view reports `prompt: "default"` so the UI can nudge.
- The prompt's optional `"error"` field (fields that could not be identified)
  is stored in `classify_error` while the status stays `done`.
- **The old summary is discarded from the pipeline**: the evaluation never
  writes the `summary` column (a re-evaluation even clears a stale legacy
  value), and no surface renders it anymore — the reflection paragraph
  stays in its own `reflection` column (API-visible via `get_item`), and
  the **only summary is the telegraph digest** (`summary_json`, §5a).

## 5a. Summarizer prompt (factual headline + telegraph F/O/Q digest)

A second, independent LLM pass condenses every article into a structured
summary — the digest rendered on each card and in the article modal — and
rewrites the article's title into a **factual, anti-clickbait headline**.
Unlike the evaluation prompt it is **built-in** (`defaultSummarizerPrompt`
in `pkg/notetype/rss/summarize.go`, not nota-resolvable yet); editing it is
a code change + restart. A fixed binding tail (`summarizeContract`) is
appended so the reply is machine-readable.

- **What it asks for** (verbatim design): ≤200 words, telegraph-style,
  each line labeled `F:` (fact), `O:` opinion + source, `Q:` quote +
  source, grouped under three questions — *What has changed in reality?* /
  *Why has reality changed?* / *What are the new implications?* — all
  translated to English except German text, no source links. Plus a
  **headline**: one plain, complete declarative sentence stating the
  article's single most important concrete fact (names, places, numbers),
  verifiably grounded in the article, no teasing/curiosity gaps/questions/
  ALL-CAPS/exclamation marks, ≤100 characters.
- **Output contract**: `{"title": "<headline>", "content": {"What has
  changed in reality?": [...], "Why has reality changed?": [...], "What
  are the new implications?": [...]}}`. Parsed tolerantly: fences/prose
  around the object, missing `content` wrapper, rephrased question keys
  (fuzzy bucketing), a top-level or content-nested `title` all recover;
  unknown keys are dropped; lines are trimmed and clipped (≤300 runes,
  ≤15 per section); the headline is unquoted, whitespace-collapsed and
  clipped (≤160 runes). A missing headline is tolerated (the UI falls
  back to the feed's original title); a reply carrying no lines at all is
  an error (one corrective retry, then `summary_status='error'`).
- **Storage**: the headline plus the three sections land in
  `ct_rss_items.summary_json` under canonical keys `title` /
  `what_changed` / `why` / `implications` with a `summary_status` machine
  (`''` legacy / `pending` / `done` / `error` / `disabled`) — separate
  from the evaluation's `classify_status`. Summaries predating headline
  generation carry no `title` key; every headline consumer (card, modal,
  saved note) falls back to the original feed title.
- **Client**: `llm.NewRSSSummarizerClient()` bound to feature
  `rss_summarize` (usage `rss_summarize` in the llm_inferencer catalog;
  default tier `small` — cheaper than the evaluation's `medium`, overridable
  via `[llm.features.rss_summarize]` or an inferencer note usage mapping).
- **Relevance gate**: only articles at/above the reader's summarize bar are
  ever summarized (the `summarize_min_points:` body rule, default 5.0;
  0 = off = summarize everything). Eligibility = classification finished
  (`classify_status='done'`) AND (legacy-unevaluated OR `points >= bar`).
  Items still awaiting/failed classification wait for their evaluation;
  below-bar items wait invisibly (no spinner) until a re-evaluation or
  `weights:` edit raises their points. The per-article `summarize_item`
  action (the modal's "Summarize" button) is the explicit, unconditional
  escape hatch. The batch submit applies the same gate — below-bar
  articles are never charged.
- **Drain**: `summarizePendingItems` runs right after the evaluation drain
  inside the same refresh job, own ≤25-item batches, 6-minute budget, gated
  on `auto_classify`. Items without stored content complete instantly with
  an empty done summary instead of burning an LLM call (and blocking the
  queue) — regardless of the relevance gate, at any points value.
  Per-item progress streams with `stage:"summarize"`.

- User message = article title + feed name + URL + content (full_content
  preferred, feed_content fallback), capped at ~10k chars.
- Client: `llm.NewRSSClassifierClient()` bound to feature `rss_classify`
  (usage `rss_classify` in the llm_inferencer catalog; default tier `medium`,
  overridable via `[llm.features.rss_classify]` or an inferencer note usage
  mapping).
- Parse: lenient JSON extraction (prose/fences tolerated); strict clipping +
  clamping into the schema; one retry with the parse error appended; failure
  ⇒ `classify_status='error'` (item stays listed; next refresh re-picks up
  pending items).
- Backend lease (`llm.BeginBackendUse`) held across the run. Pending items
  drain in ≤25-item batches until the queue is empty or an 8-minute budget
  is spent — a `reclassify_all` reset is cleared within one refresh job.
- Editing the prompt note body takes effect on next refresh /
  re-evaluation.

## 6. Rules convention (ban words / penalties / point weights — in the rss note's body)

The reader note's own body is user space: prose is ignored; only rule-shaped
lines are parsed. Matching is case-insensitive against
`title + (full_content || feed_content)`:

```
Reading list filters:            ← prose — silently ignored
# comment lines are ignored
ban: crypto giveaway             ← hard reject (any occurrence ⇒ banned=1)
ban: sponsored post
press release: 6                 ← +6 penalty points per occurrence
webinar: 2
wonderful deep dive: -3          ← negative = bonus
threshold: 8                     ← overrides config reject_threshold (0 = off)
min_points: 2                   ← points floor for evaluated items (0 = off)
summarize_min_points: 5         ← relevance bar for the summarizer (0 = off)
weights: significance=0.5, relevance=0.25, positivity=0.15, humans=0.10
```

- `ban: <phrase>` — hard reject.
- `<phrase>: <points>` — points per occurrence (negative allowed);
  per-phrase occurrence cap 10 (bounds pathological repetition). Penalty
  points subtract from the evaluation points.
- `threshold: <n>` — per-note override of `reject_threshold`.
- `min_points: <n>` — rejects LLM-evaluated articles whose computed points
  fall below the floor (default 2.0, 0 = disabled). Items classified by
  legacy prompts without evaluation data never fall below the floor.
- `summarize_min_points: <n>` — the **relevance bar for the summarizer
  pass**: only evaluated articles at/above it get an LLM digest (default
  5.0, 0 = disabled = summarize everything). Articles whose classification
  is still pending/failed wait for their evaluation first; legacy
  unevaluated rows are exempt (like `min_points`). The per-article
  "Summarize" button ignores the bar.
- `weights: <key>=<value>…` — overrides the points-formula component
  weights (aliases sig/rel/pos/hum; unspecified components keep defaults;
  values clamped to 0–1; unknown keys/malformed values warn).
- Rule-*shaped* but malformed lines (e.g. `foo: abc`, empty `ban:`) collect
  into `rules_warning` shown in the view; ordinary prose is never warned.

Points formula (`score.go`):

```
humansTerm = log10(1 + Σ affected millions) / log10(8001)      # 0..1, world pop ≈ 1.0
points     = clamp[0,10]( 10 × (wSig·significance + wRel·personalRelevance
                             + wPos·(1−negativity) + wHum·humansTerm)
                         − penalty_score )
```

Rules are re-read (from the latest `updates` row) on every refresh and on
`reapply_rules`. Body edits follow the normal note save path — the plugin
only ever reads.

## 7. Fetch pipeline

**Feed fetch** (`fetch.go`, shared client):
- `http.Client{Timeout: 20s}`, `User-Agent: MentisEterna-RSS/1.0`
- conditional GET: `If-None-Match` / `If-Modified-Since` per feed row;
  304 ⇒ `last_status='not_modified'`, skip
- response capped at 2 MB (`too_big` status for pages)
- redirect limit 5, every redirect target re-checked by the guard
- **SSRF guard**: DNS-resolve then dial only public IPs — reject
  loopback/RFC1918/link-local/fc00::/7 (protects the LAN-hosted app and
  LocalAI). Behind a `var isPrivateHost` seam so tests can run `httptest`.

**Feed parsing** (`feed.go`): RSS 2.0 + Atom 1.0 via `encoding/xml`
(namespaces: content:encoded, dc:creator), non-UTF-8 via
`x/net/html/charset.NewReader` (same new dependency as extraction). Dates
normalized (RFC1123Z/RFC1123/ISO-8601 → UTC). `item_key` = guid/atom:id,
fallback `sha256(link|title|published)`.

**Item links are untrusted** (`sanitize.go`): whoever publishes a feed — or
anyone tampering with a plain-http feed in transit — controls every
`<link>`. The reader binds item URLs to `<a :href>`, and Vue sets
attributes verbatim, so a `javascript:` link would be stored XSS waiting
for one click. Only an absolute http(s) URL (≤ 2048 runes, no ASCII control
characters) survives `safeURL`; anything else is dropped to `""` and the
item renders link-less. Applied at the persist boundary (`prepareItem`,
with `insertFeedItems` re-checking as defense in depth — the dedup key
still hashes the RAW link, so existing keys stay stable) and again at
every read boundary (view, `get_item`, `save_as_note`, and the classify /
summarize prompt loaders) so rows persisted before the guard are covered
too. The frontend re-checks every binding through `safeHref`
(`note-types/rss/url.js`) — the same two-layer boundary the mastodon
plugin uses. Tests: `sanitize_test.go`, `__tests__/url.test.js`.

**Full-content resolution** (`extract.go`): for items where feed content is
missing OR < 500 runes and `fetch_full_content` is on:
1. fetch article URL (same client + guards),
2. parse with `golang.org/x/net/html`, strip script/style/nav/aside/footer/
   header/form/iframe/svg,
3. prefer `<article>` / `<main>` / `[role=main]`; else readability-lite:
   score candidate containers by text length ÷ link density, pick best,
4. emit plain text with paragraph breaks, truncate to 200 KB,
5. failure ⇒ `full_status='failed'` (classification/view falls back to
   `feed_content`).

**Retention** (per refresh): drop items older than `retention_days` unless
`state='starred'` or `saved_note_id>0`; trim each feed to `max_items_per_feed`
oldest-beyond-cap.

## 8. Jobs & refresh orchestration (as built)

- **One job definition**, `rss/refresh_feeds`, schedule `@every 15m`. The
  jobs harness rejects empty schedules, so there are no separate ad-hoc
  definitions; the same definition serves both modes:
  - cron tick (nil payload): iterate all `ct_rss_config` notes, refresh
    readers with due feeds (per-feed interval freshness),
  - action enqueued (payload `{"note_id":N,"force":true}`): force-refresh
    that one reader.
  Iteration skips feeds fetched `< interval_minutes` ago or `enabled=0`.
- Feed fetches parallel (errgroup, max 4); classification strictly sequential
  in ≤25-item batches until the queue drains (8-min classify budget,
  bounded by the task's 10-minute timeout); then the summarize drain runs
  the same way (≤25-item batches, 6-min budget, `summary_status='pending'`
  rows, no-content rows complete instantly as done-empty).
- **Live progress**: both drains stream
  `{note_id, stage, done, total, finished}` (`stage` = `evaluate` |
  `summarize`) through the injected `notetype.ProgressReporter` emitter
  after every article; the server broadcasts it as a `plugin.progress` ws
  message, and the reader renders a stage-aware progress bar
  ("⚡ Evaluating x/y" / "✎ Summarizing x/y"; noise-free: nothing emits
  when nothing is pending).
- Result summary: `"3 feeds ok, 1 error, +12 new, 12 classified, 12
  summarized, 2 rejected"` — visible in JobQueue + broadcast via ws job
  events.
- **Ad-hoc job** `refresh_feeds_now` payload `{"note_id":N,"force":true}` —
  registered in `CronJobs()` with an empty schedule (scheduler skips it,
  `Enqueue` reaches it) — used by the "Refresh now" action.
- **JobEnqueuer** (`SetJobEnqueueFunc`): `refresh` action enqueues the ad-hoc
  job; `save_as_note` enqueues `_system/vss_index` (precedent: task plugin
  enqueues `_system/generate_subtasks`).

## 8a. Mistral Batch API mode (classify + summarize through `/v1/batch/jobs`)

When `rss_classify` / `rss_summarize` are bound to the **Mistral provider**
(remote binding on the llm_inferencer note) and the reader's `use_batch`
setting is on (default), the two LLM passes do not call per article — they
run as asynchronous **Mistral batch jobs** (50 % discount, ~15 min typical
turnaround, SLA 24 h). Other providers and local routing always use the
direct path unchanged.

- **Client** (`internal/llm/batch.go`): upload the requests as one JSONL
  file (`{"custom_id","body"}` rows, body WITHOUT the model — one model per
  job, so classify and summarize are separate jobs), create the job over it
  (`POST /v1/batch/jobs`, endpoint `/v1/chat/completions`), poll
  (`GET /v1/batch/jobs/{id}`), download the output file (`GET
  /v1/files/{id}/content` — one JSONL result row per request, carrying the
  full chat completion including usage), and delete the input/output files
  afterwards. Single-shot HTTP (no retry transport — a retried create could
  double-charge); per-request token usage is reported to the call-stats
  ledger exactly like a direct call, so batch traffic is fully accounted.
  The content-parts-array quirk is handled there too (flexString).
- **Submit** (`pkg/notetype/rss/batch.go`): the classify stage resolves the
  reader's currently scoped prompt and queues **the whole pending backlog**
  (≤ 2000 rows) as ONE job; `custom_id` = item id; items flip to
  `classify_status/summary_status = 'queued'` (invisible to the pending
  selectors, so nothing is ever submitted twice) and the job row lands in
  `ct_rss_batch_jobs` (job_id, note_id, kind, model, last polled status,
  prompt_note_id, created_at). Submit is remote-first: a crash between the
  remote job and the local row orphans one paid job (rare, cost-only) but
  never strands items. Empty-content items never enter a summarize job —
  they are stored done-empty instantly, same as the direct drain (and
  ungated, at any points value). The summarize submit applies the reader's
  relevance gate (`summarize_min_points:`): below-bar articles are never
  submitted — never charged — and stay `pending` for a direct path or a
  later raise of the bar.
- **Eligibility seams** (tests replace them): `newBatchClassifyClient`
  resolves through the **privacy-guarded** path (a high_private reader or
  prompt note downgrades to local and never reaches the batch API);
  `newPollBatchClient`/`newBatchSummarizeClient` resolve unguarded — polling
  and applying send no note content, and results of an already-paid job are
  applied even if the binding or privacy flags changed after submission. A
  binding that moved away from Mistral leaves the job unpollable until the
  age limit requeues its items.
- **Poll & apply**: every cron tick polls **all readers'** active jobs
  (independent of per-reader fetch intervals), and each `refreshNote`
  applies its own note's jobs before submitting new ones. A job with an
  output file applies its rows through the same parsers and guarded stores
  as the direct path (`storeClassificationGuarded` /
  `storeSummaryGuarded` expect `status='queued'`: an item re-pended by
  `reclassify_all` mid-flight is never overwritten by the stale result);
  row errors and malformed replies become per-item `error` statuses (no
  corrective retry exists in batch mode); items whose result rows are
  missing fall back to `pending`. Terminal failures (FAILED /
  TIMEOUT_EXCEEDED / CANCELLED) and jobs past the 25 h age limit requeue
  everything to `pending` and delete their rows. Per-note mutexes serialize
  submit/apply (refresh tasks run with MaxParallel 2).
- **Actions**: the bulk maintenance actions ride the same machinery —
  `evaluate_missing` / `summarize_missing` exclude `queued` items (never
  double-bill in-flight work); `reclassify_all` intentionally re-pends them
  (explicit overwrite; the guard keeps the stale result out). The
  per-article modal Summarize button stays **direct** — one item, instant
  feedback, no batch round-trip.
- **View / UI**: `view.batch` lists the in-flight jobs (kind, last polled
  status, model, submitted-at, queued count) and `counts.queued_classify` /
  `counts.queued_summarize` count the items in flight; the reader shows a
  "⏳ Mistral batch · evaluate: running · N queued" line instead of the live
  per-article progress bar (which cannot exist in batch mode), item cards
  show an "in batch" chip, and Settings carries the `use_batch` toggle.
- **Tests**: `go test ./internal/llm/ -run TestBatch` (wire shapes against a
  Mistral-shaped stub), `go test ./pkg/notetype/rss/ -run
  'Batch|ClassifyStage|SummarizeStage|BulkActions|ViewExposes'` (submit,
  apply, guard, requeue, age cap, fallbacks, view).

## 9. Actions (manifest dispatch)

| ID | Params | Behavior |
|---|---|---|
| `refresh` | `{}` | Enqueue `rss/refresh_feeds` `{note_id, force}`; returns `{run_id}` |
| `save_as_note` | `{item_id}` | Create child note (type `standard`) under the reader note: INSERT `notes` (title, type, parent) + `updates` (markdown: link/author/date, **Summary section** from `summary_json` only — the discarded old summary never renders, evaluation line, content). The note's **title is the generated factual headline** when one is stored (fallback: the feed title), and the original feed title rides along as an "Original title" meta line; enqueue `_system/vss_index` `{note_id}`; set `saved_note_id`, state→`read`; returns `{note_id}` for navigation |
| `set_item_state` | `{item_id, state}` | `read` / `new` / `starred` / `rejected` (manual reject) |
| `get_item` | `{item_id}` | Return one article with its stored content for inline reading — `full_content` preferred (`content_source:"extracted"`), `feed_content` fallback (`"feed"`), empty when neither stored — plus the full metadata the view omits, including the evaluation (significance, negativity, relevance, humans ×4, reflection, points, evaluated) and the summary fields (`structured_summary` parsed, `summary_status`, `summary_error`). Content is kept out of the view payload (size) and loaded on demand by the reader modal; `RefreshStrategy: none` (pure read, no ws notify); rejected items stay viewable |
| `reclassify` | `{item_id}` | Re-run the LLM evaluation synchronously (60 s bound) with the currently-scoped prompt; recomputes points; returns `{points, significance, negativity, personal_relevance, reflection, tags}` (no summary — the digest is the summarizer's) |
| `reclassify_all` | `{}` | Queue **every** article for a fresh evaluation (`classify_status` → `pending`, errors cleared — existing scores are overwritten by the drain) and schedule a force refresh whose classify stage drains the queue; returns `{reset, run_id}`. Exposed in the reader's **Settings → LLM evaluation** behind a warning confirmation (one LLM call per article) |
| `evaluate_missing` | `{}` | Queue **only articles with no evaluation** (`evaluated = 0` minus items already queued in a batch job: legacy keyword-classified rows, errored runs, still-pending ones; already-evaluated scores are kept) and schedule the same drain refresh; returns `{reset, run_id}`. Settings button carries the live unevaluated count |
| `summarize_item` | `{item_id}` | Run the built-in summarizer on one article synchronously and store the factual headline + F/O/Q digest; returns `{item_id, structured_summary}`. Article-modal "Summarize" button (also refreshes an existing digest); **ignores the relevance gate** (explicit per-article intent); errors (no stored content, LLM failure) are recorded on the item |
| `summarize_missing` | `{}` | Queue **only articles without a stored summary** (`summary_status NOT IN ('done','queued')` — in-flight batch items are never double-billed: `''` rows predating the summarizer, errored runs, pending ones; existing summaries are kept) **and above the relevance gate** (see `summarize_min_points`; below-bar articles are skipped, not requeued) and schedule the drain refresh; returns `{reset, skipped_below_gate, summarize_min_points, run_id}`. Settings button carries the live gated unsummarized count, behind a confirmation (one LLM call per article) |
| `reapply_rules` | `{}` | Re-read body rules, recompute penalty/banned AND points for all items (no LLM); returns counts incl. `min_points` |

## 10. View + frontend

`BuildView` (single `rss` view):

```json
{
  "settings":  { /* config echo */ },
  "feeds":     [ {"id","name","url","enabled","last_fetch_at","last_status","last_error","new_count"} ],
  "prompt":    { "note_id": 12, "title": "My prompt", "default": false } | { "default": true },
  "rules_warning": "line 4 ignored: 'foo: abc'",
  "summarize_min_points": 5.0,
  "items":     [ /* ≤200, not rejected: id, feed_id, feed_name, title, url, author, published_at,
                     structured_summary, summary_status, category, tags, quality, significance,
                     negativity, personal_relevance,
                     affected_now_direct, affected_now_indirect, affected_future_direct,
                     affected_future_indirect, points, evaluated, classify_status,
                     penalty_score, penalty, banned, state, saved_note_id, full_status */ ],
  "rejected":  [ /* ≤50 computed-rejected, same shape */ ],
  "counts":    { "total", "new", "read", "starred", "rejected", "pending_classify",
                 "queued_classify", "evaluated", "unevaluated", "pending_summarize",
                 "queued_summarize", "summarized", "unsummarized" }
}
```

Views resolve scopes live (cheap queries) — hierarchy edits reflect on the
next view load. The view payload carries the evaluation columns (small
floats) **and the parsed F/O/Q digest** (`structured_summary`; the card
renders it directly so articles are skimmable from the list). The old
`summary` column ships nowhere: it is not in the view payload and the UI
never renders it. The reflection paragraph rides only in `get_item` (the
evaluation's own rationale, not a summary). `pending_summarize` /
`unsummarized` count only articles the relevance gate would actually
summarize (they match the drains and the Summarize missing action); the
card's "⏳ summarizing…" spinner applies the same eligibility so below-bar
articles never look stuck.

Frontend (`frontend/src/note-types/rss/`):

- registry entries:
  - `rss` — "RSS Reader", async `RssNoteType.vue`, `defaultChildType:
    "standard"` (children are saved articles + the optional prompt note)
  - `rss_prompt` — "RSS Prompt", `component: null` (body textarea path, same
    as `standard`), no custom data
- **Viewer**: feed status line + Refresh button. Working state and view
  renewal are **driven by the ws `jobs.changed` events** (the rss plugin's
  refresh runs are broadcast on every lifecycle change — planned/running/
  done/errored — same source JobQueue.vue listens to): the view re-fetches
  when the job finishes, so the spinner and the "N evaluating" chip settle
  with the real job, never before, never indefinitely. While the drain
  runs, the plugin's per-item `plugin.progress` ws stream drives a live
  "⚡ Evaluating x/y" progress bar (framed + colored against the dark
  tokens). No polling: the working state settles from the job-done event
  and the drain's `finished` progress frame, with a 12-minute watchdog
  timer bounding the wait (the live event bus replays missed events
  across reconnects, see AGENTS.md § Live Event Stream).
  The toolbar keeps **Refresh feeds** / **Reapply rules** and surfaces a
  hint line when articles have no evaluation or summary yet (pointing at
  Settings).
  Sort picker (default **unread first ·
  ★ points**; also best-points / newest / oldest), filter
  chips (feed / state), item cards: the **headline** (the summarizer's
  factual anti-clickbait title when stored, original feed title otherwise;
  the tooltip carries the original), ★ points badge (green/amber/red tint by
  negativity; tooltip = significance/negativity/relevance/humans/penalty
  breakdown), legacy category + Q badges, penalty badges (tooltip from
  `penalty_json`), the **telegraph digest** (F/O/Q lines under
  "What changed / Why / New implications" headers — the only summary the
  card shows; "⏳ summarizing…" while queued, nothing before the first
  digest), actions: open
  original (external), Save as Note (→ navigate), Star / Read / Reject /
  Re-evaluate; collapsed "Rejected" toggle; item content stays out of the
  view — the modal loads it through `get_item`. Prompt status chip: shows
  which prompt is in scope or nudges "add an RSS Prompt note" (add-child
  flow with the type picker).
- **Article viewer**: clicking a card's title (or its "Read" button) opens
  a reading modal that loads the article's stored content on demand through
  the `get_item` action — the extracted full text, else the feed snippet
  (labelled as such), else a link to the original. The modal carries the
  item's meta chips (feed, author, date), the full evaluation (★ points,
  significance, negativity, relevance chips, humans-affected line,
  evaluation notes from the model's `error` field), the **F/O/Q digest**
  rendered under the three question headers (the only summary shown — the
  discarded old summary column and the reflection paragraph never render
  anymore), digest-gating hints ("⏳ Summary queued…" / "No summary yet" /
  ⚠ failed, retry via the button), and a **Summarize** button that runs the
  per-item summarizer synchronously and refreshes the open modal; plus the
  same actions as the card (Star / Read / Save as Note / Re-evaluate); Esc
  or Close dismisses. Rejected (dimmed) cards are readable the same way.
- **Editor**: feeds add/remove/edit (url, name, enabled), interval,
  threshold, full-content, retention/cap inputs, classify toggle
  (`usePluginAction` / `useNoteTypeDraft` composables; hydrate-on-`note.id`
  guard pattern).
- Reminder chip in-edit mode: rules (ban words) are typed in the note body,
  not the config panel.
- **Settings → LLM evaluation & summaries** section (feedback lines + ⚡
  progress bar render in edit mode too): **Evaluate missing (N)** queues
  only the articles without an evaluation (count from
  `counts.unevaluated`); **Summarize missing (N)** queues only the articles
  without a stored summary (count from `counts.unsummarized`), behind a
  confirmation — one LLM call per article; **Re-evaluate ALL…** is guarded
  by a ⚠️ warning confirmation — it overwrites every existing score and
  costs one LLM call per article. All three run as the background drain
  job, and the two "missing" actions never touch each other's results.
  The progress bar is stage-aware (⚡ Evaluating / ✎ Summarizing), and the
  article modal's **Summarize** button runs the per-item summarizer
  synchronously.

## 11. Wiring changes outside the plugin (complete list)

| File | Change |
|---|---|
| `go.mod` / `go.sum` | add `golang.org/x/net` (+ `golang.org/x/text` indirect) |
| `pkg/notetype/builtins/builtins.go` | blank import `pkg/notetype/rss` (registers both types) |
| `internal/llm/ollama.go` | export `ChatMessage` + `ChatClient.Complete([]ChatMessage)` (wraps private `complete`) |
| `internal/llm/tiers.go` | featureSpecs `"rss_classify"` (default tier medium) + `"rss_summarize"` (small) + `NewRSSClassifierClient()` / `NewRSSSummarizerClient()`; usage catalog entries for both |
| `config.default.toml` | Built-in tiers `rss_classify = medium`, `rss_summarize = small` (shown as commented optional overrides; unset features use these defaults) |
| `frontend/src/note-types/registry.js` | 2 entries above |
| `AGENTS.md` | plugin rows in the reference-implementation table + pointer to this doc |
| `docs/RSSReader.md` | this plan |

No `internal/server` changes (plugin cron auto-registration, JobEnqueuer
injection, `/note-types` catalog already generic). Manifests: both Category
"Information"; `rss` SortOrder 500 (config/view/actions, custom editor +
viewer), `rss_prompt` SortOrder 501 (marker — renders through the body
textarea like `standard`).

## 12. Testing

- `plugintest.Run` battery ×2: `rss` config round-trip (Valid = §4 payload,
  Invalid = `{"feeds":[{"url":"ftp://x"}]}`); `rss_prompt` passes with empty
  test data (config-less marker).
- `scope_test.go`: prompt resolution — descendants, siblings, uncle-level
  override, nearest wins, ties (lowest id + warning), none (default
  flagged), reader moved rebinds.
- `feed_test.go`: RSS 2.0 + Atom fixtures, CDATA/escaped HTML in
  content:encoded, date variants, guid fallback, charset handling.
- `extract_test.go`: golden HTML pages (article/main found, readability
  fallback, script stripping, oversize).
- `rules_test.go` / `score_test.go`: body parsing (prose ignored,
  malformed warned), ban matching, penalty points, occurrence cap, threshold
  override; `min_points`/`weights` rules, the points formula
  (significance/relevance/positivity/humans/penalty; clamps and floor).
- `classify_test.go`: stub classifier via the `newClassifier` seam; contract
  framing; evaluation parse (clamps/clips, old-summary discard — the
  reflection never leaks into a summary, legacy-shape tolerance),
  invalid-JSON retry then error status, batch
  drain, weights+penalty flowing into the stored points; item
  `prompt_note_id` snapshot.
- `classify_test.go` also covers the progress stream: per-item events
  (`{done,total,finished}`), silence on empty drains and without the
  injected emitter, errored classifications still advance the bar; the
  server side (`internal/server/live_ws_test.go`) tests the ws broadcast
  and wire round-trip. The summarize stage adds `stage:"summarize"`
  labeling (asserted in `summarize_test.go`); the other progress semantics
  are shared through `reportEvaluationProgress`.
- `summarize_test.go`: stub summarizer via the `newSummarizer` seam —
  parse table (contract shape, fences/prose, missing wrapper, fuzzy keys,
  clamps, drop unknown keys, no-lines error), rapid PBT (reply ⟷ stored
  roundtrip + key-bucketing stability), drain battery (done/error status,
  contentless items complete without an LLM call, legacy `''` rows never
  auto-drained, `auto_classify` gate, one corrective retry), staged
  progress, `summarize_item` / `summarize_missing` actions (queue
  targeting + existing-summary preservation + drain job enqueue), view
  counts (`summarized`/`unsummarized`/`pending_summarize`) + ItemView
  digest, `get_item` summary fields, `save_as_note` digest markdown, and
  the pre-summarizer table upgrade (`migration_test.go`).
- `view_eval_test.go`: computed rejection — evaluated items below
  `min_points` rejected (default floor), `min_points: 0` disables, floor
  raised via body rule; evaluation columns round-trip into the view.
- `refresh`/`actions` tests with `httptest` (SSRF seam flipped on):
  dedup by item_key, 304 skip + etag persistence, retention trim, cascade
  delete (delete reader note → feeds + items gone), `save_as_note` inserts
  `notes`+`updates` + enqueues `_system/vss_index` (recorded via injected
  enqueue stub), `reclassify_all` resets statuses + schedules the drain
  refresh, `reapply_rules` recomputes points, `get_item` round-trips the
  evaluation.
- Frontend: smoke test if component-test conventions exist; otherwise
  manual QA checklist (create reader → add feed → items appear → body rules
  → rejected toggle → save as note).

## 13. Milestones (each ends with a green build + `go test ./...` + `npm run build`)

| # | Milestone | Contents | Size |
|---|---|---|---|
| M1 | Types & skeleton | 2 manifests + registration, DDL, config V/S/L + validation, registry entries (placeholder component), plugintest ×2 passes | S |
| M2 | Fetch & store | feed.go, fetch.go (SSRF/caps/etags), extract.go + x/net dep, cron + ad-hoc job, refresh action, retention, view items + feed viewer/editor UI | **L** |
| M3 | Prompt + classification | scope.go (nearest-wins resolution), llm Complete export + feature binding, prompt loading + default prompt, batch classify + retries, reclassify action, UI badges/summary | M |
| M4 | Rules & rejected | body rules parser + scoring, rejected bucket + thresholds, reapply_rules, UI rejected toggle + penalty tooltips + rules-warning chip | M |
| M5 | Save & polish | save_as_note, item states, prompt nudge, docs/AGENTS/config updates, final QA + FrontEndDist build | S |

## 14. Future extensions (explicitly out of scope for v1)

- MCP tools (`list_rss_items`, `save_rss_item_as_note`) on the task-tool pattern
- One prompt note serving several readers by shared placement (already falls
  out of scope resolution); prompt-history per item (re-classify comparison)
- Same-story dedupe across feeds; OPML import/export; illustrated markdown extraction
- Scheduling windows per feed; auto-save high-quality items as notes by rule

---

## 15. Jev-judged scoring (v2)

Status: **implemented** (rollout stages 1–7, see §15.11). It supersedes parts of
§5 (prompt contract) and §6 (points formula) **on the Jev path**. Settled with the user: the
judge is the **actual Jev decision-model API** (not a re-implementation of
its pattern); its config lives in a **nested Jev block inside the
llm_inferencer note**; on the Jev path the **reflection paragraph is
dropped** and **tags come from a body `tag:` vocabulary** judged as noul
questions; scoring stays customizable through **user-defined `formula:`
expressions**.

### 15.1 What Jev is (and why it judges)

Jev (TypeSafe AI) is a "System One" decision model: **state in → typed
probabilistic decisions out, no text generation**. One HTTP call:

```
POST https://api.typesafe.ai/v1/systemone
Authorization: Bearer <key>
{"model": "jev-1.16.0", "state": <string|object|array>,
 "questions": {"<id>": {"type": "noul"|"score"|"choice",
                        "instructions": "...", "criteria": ...}}}
```

- **Question types**: `noul` (yes/no → one probability, no confidence),
  `score` (2–10 ordered levels → per-level `probabilities`, a continuous
  expected level index, `legend`, `confidence`), `choice` (≤255 options →
  per-option `probabilities`, argmax `choice`, `confidence`).
- **Response**: `{model, answers: {...}, usage: {input_tokens,
  output_tokens}}` — `model` echoes the **versioned** model that answered
  (log it); `usage.input_tokens` is the sole billing basis (~$0.042/M input
  tokens, output free; intro rate $0.021 until 2026-12-31). 70–500 ms per
  call; the state is read once and all questions are evaluated in parallel.
  Limits: ≤64k tokens/request, state + any one question ≤32k tokens.
- **Errors**: 400/401/413/415/422 = do not retry; 429 = backoff honoring
  `retry-after`; 529 = backoff 1s→2s→4s + jitter; overall timeout.
- **Why it judges better than a generating LLM**: today's classifier
  free-generates numbers (uncalibrated, scale-drifting, format-fragile).
  Jev returns **calibrated distributions over code-owned option sets**;
  dimension values become **expected values computed in code** — exactly
  TypeSafe's composite-scoring guidance: the model produces atomic typed
  judgments, code normalizes/weights/vetoes, every raw distribution is
  retained, and composite confidence = **min across questions**.
- **Jev generates no text**: the reflection paragraph is not produced on
  the Jev path; the summarizer pass (factual headline + F/O/Q digest,
  §5a) stays on the chat LLM; tags come from a body vocabulary judged as
  noul questions (§15.3).

### 15.2 Configuration: nested Jev block in the llm_inferencer note

The singleton note **keeps its chat provider** (openrouter/mistral/
compatible) untouched — archive chat, rss_summarize, titles etc. are
unaffected. Its config gains an optional **`jev` object**:

```json
"jev": {"base_url": "https://api.typesafe.ai", "model": "jev-1.16.0",
        "api_key": "<write-only>", "api_key_set": true}
```

- `api_key` is **write-only** with exactly the existing key's semantics
  (empty on save keeps the stored key; removal via a new `clear_jev_key`
  action; `api_key_set` is read-only). `base_url`/`model` default to
  `https://api.typesafe.ai` / `jev-1.16.0` (pin versioned model IDs).
- **UsageBinding gains a fourth mode `{jev: true}`** (exactly-one-of is now
  tier | model | local | jev), valid **only for decision usages**:
  `internal/llm.UsageSpec` gains a `Decision` flag and `rss_classify` is
  marked `Decision: true`. Validation rejects `{jev: true}` on non-decision
  usages and when the note has no `jev` block; `sanitizeConfig` resolves
  conflicts (local > jev > tier > model) and drops inert jev bindings.
- **Storage**: `ct_llm_inferencer_config` gains `jev_base_url`,
  `jev_model`, `jev_api_key` columns (ALTER TABLE via a new
  `ensureConfigColumns` helper mirroring the rss plugin's
  `ensureItemColumns` pattern); SaveConfig/LoadConfig round-trip the block
  like the rest of the config (plugintest covers the shape).
- **Resolution** (additions in `pkg/notetype/llminferencer/resolve.go`):
  - `ResolveJev(db, usage) (*llm.JevClient, ResolvedJev, error)` — singleton
    note → usage bound `{jev: true}` + jev block present + key set →
    `llm.NewGuardedJevClientWithKey(baseURL, model, key)` tagged source
    `"jev"` (new `llm.ChatSourceJev`); otherwise **nil** (no binding).
    Refuses non-decision usages.
  - `ResolveJevForNotes(db, usage, noteIDs...)` — privacy guard mirroring
    `ResolveChatForNotes`: any high_private content note → **nil + warning**
    (the caller falls back to the local LLM path; Jev is remote and never
    receives private content).
  - `ResolveChat` **ignores** `{jev: true}` bindings (`bindsUsage` returns
    nil for them), so chat resolution is byte-identical to today.
  - `ResolvedJev` mirrors `ResolvedChat` (`{Usage, Source: "jev",
    InferencerNoteID, BaseURL, Model, Warning}`).
- **SSRF**: the note-sourced jev `base_url` is untrusted input like any
  note-sourced provider URL — `validateBaseURL` at save time plus the
  dial-time guard in `internal/llm/ssrf.go`; escape hatch
  `MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1` (same as chat clients).
- **Stats ledger**: every Jev call reports through `emitCallStats` with
  `Source: "jev"`, `Provider: "jev"`, `Model` = the versioned model echoed
  in the response, `PromptTokens` = `usage.input_tokens`, `DurationMS`, and
  `OK`/`Error` on failure — the llm_inferencer view aggregates them like
  chat calls (the local↔remote split gains a jev routing source).
- **Actions**: `test` gains a Jev arm (one tiny noul question, reports the
  answering model + probability); `list_models` is not applicable to Jev
  (hidden in the UI); new `clear_jev_key` action.
- **Frontend** (llm_inferencer component, stage 6): a "Jev (decision
  model)" section (base URL, model, write-only key + set indicator, test
  button) and a "Jev" option in the usage-binding picker, shown only for
  decision usages.

### 15.3 The Jev question set (`pkg/notetype/rss/jev.go`, code-owned)

One `Decide` call per article; `state` = `{"title", "feed", "url",
"content"}` (content capped at `classifyMaxRunes` = 10k runes as today;
`url` through `safeURL`). Questions (instructions code-owned and versioned
with the app, per TypeSafe's guidance — custom `rss_prompt` notes steer
only the LLM fallback path):

| Question id | Type | Criteria | Code-owned value mapping |
|---|---|---|---|
| `significance` | score | 8 levels: none, minimal, low, moderate, noticeable, high, very_high, maximum | values [0, 0.1, 0.2, 0.3, 0.5, 0.7, 0.8, 1.0] → `sig = Σ pᵢ·vᵢ` |
| `negativity` | noul | "the event is net-negative/harmful for humanity" | `neg` = the noul probability |
| `relevance` | score | 5 levels: none, mild, high, very_high, extreme | values [0, 0.3, 0.6, 0.8, 1.0]; instructions embed the personal context (Germany/EU, cloud/Go/distributed systems, medical breakthroughs) moved from the default prompt |
| `affected_now_direct` / `affected_now_indirect` / `affected_future_direct` / `affected_future_indirect` | choice | 6 options: none, thousands, millions, hundreds_of_millions, billions, everyone (with descriptions) | values in millions [0, 0.001, 1, 100, 1000, 8000] → expected millions per dimension |
| `tag_<slug>` (one per body `tag:` rule, cap 20) | noul | "Is this article substantially about \<name\>?" | p ≥ 0.5 ⇒ tag applied; probability stored |

Dimension values are **expected values over the returned probabilities**
(no self-consistency sampling needed — Jev returns distributions natively).
Item `conf` = **min confidence across the confidence-bearing answers**
(score/choice carry confidence; noul does not; default 1.0 when none).
Every raw distribution lands in `decisions_json` (audit requirement).

### 15.4 Judge selection & drain integration

- New body rule **`judge: auto|jev|llm`** (default `auto`): `auto` = Jev
  when `ResolveJevForNotes` yields a client, else the LLM path; `jev` = Jev,
  falling back to the LLM path **with a view warning** when unresolvable
  (no binding/key, or high_private — fail-safe, the reader keeps working);
  `llm` = today's classifier, unchanged.
- `classifyPendingItems` resolves the judge once per drain. Jev path: one
  `Decide` call per item, sequential, progress stream unchanged (70–500
  ms/call fits the 8-minute budget); results stored via a new
  `storeJevClassification` writing the same evaluation columns with the
  expected values + points via the formula + `evaluated=1` +
  `reflection=''` + `tags_json` from the tag vocabulary + `decisions_json`
  + `confidence` + `judge='jev'` + `prompt_note_id=0` (the question set is
  code-owned, no prompt note involved). API errors → `classify_status=
  'error'` (retried next refresh; the client retries 429/529 internally
  with backoff).
- New `ct_rss_items` columns via `ensureItemColumns`: `decisions_json TEXT
  NOT NULL DEFAULT ''`, `confidence REAL NOT NULL DEFAULT 1`, `judge TEXT
  NOT NULL DEFAULT 'llm'`.
- Re-evaluation on the Jev path **overwrites the evaluation columns**
  (tags_json from the tag vocabulary, reflection cleared) — the same
  "current judge owns the columns" semantics as today.
- **Batch mode (§8a) applies to the LLM path only** — on the Jev path no
  batch submit happens (Jev is direct and fast); the view notes it. The
  summarizer is unchanged (chat LLM, batch-eligible as today).
- `reclassify` / `reclassify_all` / `evaluate_missing` keep their queue
  mechanics; the drain/action picks the judge per reader. `reapply_rules`
  recomputes points from **stored columns** via the formula — LLM-free, and
  works for jev-judged items.

### 15.5 Custom formula (carried over from the v1 design)

- Body rule **`formula: <expression>`**, evaluated by a safe interpreter
  (`pkg/notetype/rss/formula.go`: recursive-descent parser → AST →
  evaluator; never `eval`, no I/O, no loops; depth cap 64, length cap 500
  runes; unknown identifiers/functions are parse errors → `rules_warning` +
  fallback to the default formula).
- Operators `+ - * /` (binary + unary minus) and parentheses; functions
  `min(a,b) max(a,b) clamp(x,lo,hi) abs(x) sqrt(x) log10(x)`.
- Variables — all derived from **stored item columns** on both paths, so
  `reapply_rules` recomputes without any LLM call: `sig`, `neg`, `rel`,
  `hum` (log-compressed humans term), `humans` (total millions), `penalty`,
  `conf`. Result clamped to [0,10], rounded 2dp; non-finite results:
  +Inf→10, −Inf→0, NaN→0 + warning.
- No `formula:` rule ⇒ the **default formula** built from the effective
  `weights:` exactly as today — one code path
  (`computePoints(m, scoring, penalty)`); `formula:` wins over `weights:`
  (the view warns).
- `classificationWeights(db, noteID)` is replaced by
  `classificationScoring(db, noteID) Scoring` (`{Weights, Formula, Judge}`);
  all four points-computing call sites migrate (`storeClassificationGuarded`
  + the new Jev store, the `reclassify` action, `actionReapplyRules`, the
  batch apply).

### 15.6 Body rules summary (reader note body — plugin read-only)

```
judge: auto                  # auto|jev|llm — which backend judges articles
formula: 10*(0.6*sig + 0.4*rel) - penalty
tag: cloud computing         # optional tag vocabulary → one noul question per tag (Jev path)
weights: sig=0.5 rel=0.25 pos=0.15 hum=0.10   # default-formula weights
ban: crypto giveaway         # unchanged
press release: 6             # unchanged
threshold: 8                 # unchanged
min_points: 2                # unchanged
summarize_min_points: 5      # unchanged
```

Malformed rule-shaped lines collect into `rules_warning` (unchanged
pattern); prose is ignored.

### 15.7 View / frontend

- View gains `scoring: {judge, judge_requested, formula, custom, weights,
  jev: {configured, key_set, model, base_url, warning}}` and per-item
  `judge` + `confidence`. Implementation note (deviation): the raw
  per-item `decisions` distributions are NOT in the list payload (size —
  same reasoning as article content); `get_item` / `reclassify` responses
  carry them for the article modal.
- Cards: judge chip (jev/llm) with confidence; the article modal shows the
  raw decision distributions; the points tooltip shows the formula's
  variable values.
- Settings: read-only effective judge/formula/warnings display plus Jev
  status from the inferencer-note resolution; editing stays in the note
  body / inferencer note per project convention (no UI editor in v2).
- `get_item` / `reclassify` responses carry decisions + confidence + judge.

### 15.8 Privacy, SSRF, stats (recap)

- high_private reader or prompt note → Jev is never called
  (`ResolveJevForNotes` → nil) → local LLM path via `ResolveChatForNotes`;
  warning recorded; the ledger shows the routing.
- Note-sourced Jev `base_url` → `validateBaseURL` + dial-time SSRF guard;
  `MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1` escape hatch.
- Every Jev call reports to the call-stats ledger (source `"jev"`, input
  tokens, versioned model, latency, errors).

### 15.9 Compatibility

Existing items and points are unchanged until re-evaluated or
`reapply_rules`; the LLM path behaves byte-identically to today (legacy
numeric replies still parse); Mistral batch mode is unchanged for the LLM
path; notes without a `jev` block resolve exactly as today; new columns
default so pre-v2 rows read cleanly.

### 15.10 Tests

- `internal/llm/jev_test.go`: wire shapes against an httptest stub —
  request serialization per question type, response parsing (legend,
  probabilities, confidence, usage, versioned model echo), 429/529 backoff,
  401/422 no-retry, timeout, stats emission with source `"jev"`.
- `pkg/notetype/llminferencer/`: plugintest config round-trip with the jev
  block + `{jev: true}` binding; validation errors (jev binding on a
  non-decision usage, jev binding without a jev block); `ResolveJev` /
  `ResolveJevForNotes` (binding, missing key, high_private downgrade,
  non-decision refusal); `ResolveChat` unaffected by jev bindings; column
  migration; the `test` action's Jev arm.
- `pkg/notetype/rss/`: `jev_test.go` (question-set build incl. tag rules
  and caps, expected-value extraction, conf = min, humans mapping, store
  semantics incl. reflection cleared + tags from vocabulary + judge column,
  drain judge selection auto/jev/llm + fallback warning + high_private,
  error handling, `reapply_rules` with a formula on jev-judged rows, view
  exposure); `formula_test.go` (grammar, errors, non-finite handling,
  default-formula ≡ legacy golden cases); `rules_test.go` (`formula:` /
  `judge:` / `tag:` parsing + warnings + fallback); `score_test.go`
  equivalence; `migration_test.go` (new columns on a pre-v2 table).
- e2e: new `frontend/scripts/e2e/lib/mockjev.mjs` (implements
  `POST /v1/systemone` with deterministic answers incl. probabilities,
  confidence and usage; the runner sets the SSRF escape-hatch env like for
  mockmastodon) + new `frontend/scripts/e2e/specs/jev.mjs` (registered in
  the runner's `specFiles` after `notetypes.mjs`): the spec configures the
  inferencer note's jev block through the real UI, sets `judge: jev`, and
  asserts decision chips, points, vocabulary tags, the modal's decision
  rows, the `judge: llm` override and the high_private local fallback;
  `node scripts/e2e-import-check.mjs` runs (new lib file must be
  git-tracked; the runner's `specFiles` list is updated when a spec file
  is added).
- Full runs: `go build ./...`, `go test ./internal/llm/
  ./pkg/notetype/llminferencer/ ./pkg/notetype/rss/`, frontend jest +
  `npm run lint` (zero findings) + build, e2e `--filter rss`.

### 15.11 Rollout stages (each ends green: build + package tests)

Status: stages 1–7 done.

1. ~~`formula.go` interpreter + tests (pure, no LLM).~~ done
2. ~~`rules.go` (`formula:`, `judge:`, `tag:`) + `score.go` Scoring spec +
   call-site migration + tests.~~ done
3. ~~`internal/llm/jev.go` client + `"jev"` stats source + tests.~~ done
4. ~~llminferencer: config schema, columns, `ResolveJev`/`ResolveJevForNotes`,
   actions + tests.~~ done
5. ~~rss `jev.go`: question set, drain integration, storage, judge selection
   + tests.~~ done
6. ~~`view.go` + Vue (rss reader + llminferencer note) + jest tests.~~ done
7. ~~mockjev e2e + spec updates + import-check + docs reconciliation
   (§5/§6/§8a notes, `docs/LLMInferencer.md`, AGENTS.md) + full suite.~~ done —
   `frontend/scripts/e2e/lib/mockjev.mjs` (mock `POST /v1/systemone`,
   `Bearer e2e-jev-key` auth, deterministic probability distributions,
   per-article title tracking) + `frontend/scripts/e2e/specs/jev.mjs`
   (7 user-story cases: jev block config with write-only key, test
   connection, usage-picker binding, `judge: jev` reader with tag
   vocabulary judged by the mock, article modal decisions + judge chip,
   `judge: llm` override, high_private local-LLM fallback) wired into
   `e2e-run.mjs` after `notetypes.mjs`; import-check green; the spec
   passes 7/7 in isolation and inside the full-suite run.

Minor calls made in this design (flag if you want them changed): judge
fallback = LLM path with a view warning (fail-safe); the Jev path clears
`reflection` and rewrites `tags_json` on re-evaluation; tag vocabulary
capped at 20; `clear_jev_key` is a separate action from `clear_api_key`.
