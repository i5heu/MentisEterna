# MentisEterna

> ☠️🚨⚠️⚠️⚠️ Do not use this. ⚠️⚠️⚠️🚨☠️   
> This is a terrible generated mess of doom i created for prototyping.  
> I only use it in a private VPN and behind a reverse proxy with basic auth.   
> It is absolutly not secure or safe to use.   


As I am building for a long time now on [OuroborosDB](https://github.com/i5heu/ouroboros-db/) for personal knowledge management systems (PKM), I recognized that my inital ideas how a UI for it would look like where not overtaken by a desire for a radical diffrent way how i wanted to interact with my PKM. This is why i created this explorative project to test out a UI paradigm that i always have thought as the ideal but never had the chance to see it in action since no one bothered to build it a pkm in that way.

<p align="center" style="margin: 2em;">
    <img width="280" height="280" style="border-radius: 3%; max-width: 100%" alt="Logo of OuroborosDB" src=".media/MentisEterna_logo.svg">
</p>


## Desgin Paradigm
- **Minimum Decisions**: Any decision that doesn't have to be made is a good decision. The System should make as many decisions as possible for the user to reduce friction and cognitive load.
- **Chat-like UI**: The interface mimics a conversation, each reply is a note. Nested Notes from threads.
- **Note Types**: Everything is a Note except Files. Note types have different logic, schemas, renderers and jobs for lists, indexes, recipes, tasks, journals, etc.
- **Every Thought a Note**: The UI encourages breaking down information into atomic, linked notes.
- **Hotkey-Driven**: Every action has a hotkey. The UI is fully navigable and usable without a mouse.
- **Knowledge Retrieval Maxxing**:
  - Search must be meaningful and fast.
    - Semantic search
    - Search by title, content, tags, and note type.
    - OCR - search of text in images and pdfs.
    - Speech to text - search of spoken content in audio notes.
  - UI must encourage linking and backlinking.
  - Optional automatic title generation and tagging based on content.
  - Editor must recomend related concepts from notes.
  - Editor must recomend web links relatefd to the content.
- **Automation as much as possible**: The system should automate everything it can to lower the friction of creating, maintaining and retrieving knowledge.
- **Audio Notes**: Audio recording notes are first class citizens.


## Usage
All non-secret configuration lives in a TOML file (default `config.toml`). Copy
the fully-documented template and edit it:

```bash
cp config.default.toml config.toml
# then edit config.toml: [llm] base_url + model names/tiers, [media] cache_dir
# and endpoint definitions, [jobs]/[recipe] workers, [printer], etc.
```

Run the server (it reads `config.toml` by default):

```bash
go run ./cmd/server/ --create-db   # first run
go run ./cmd/server/               # subsequent runs
```

Secrets (API keys, backup encryption key) stay in the environment:

```bash
export BACKUP_ENCRYPTION_KEY="$(openssl rand -hex 32)"   # encrypted backups
# Per-endpoint S3 credentials (endpoint definitions live in config.toml under
# [media.endpoints]):
export MEDIA_S3_PRIMARY_ACCESS_KEY_ID="XXX"
export MEDIA_S3_PRIMARY_SECRET_ACCESS_KEY="XXX"
```

Security review checklist: [`docs/SecurityChecklist.md`](docs/SecurityChecklist.md)

## Docker Compose

Build and run with Docker Compose:

```bash
# .env is loaded automatically by Docker Compose
# Edit config.toml as needed, especially:
#   For local use: [server] public_base_url=http://localhost:8080
#   For non-localhost deployments: [server] public_base_url=https://notes.example.com

docker compose up --build
```

By default, Compose publishes the app directly at `http://localhost:8080`.
The bundled Caddy auth proxy has been removed; the Go server now performs its
own request hardening.

If you want the Go process itself to serve HTTPS, mount your certificate and
key into the container, then set `[server] tls_cert_file`, `[server] tls_key_file`,
and a matching `[server] public_base_url=https://...` in `config.toml`.

Notes:
- Browser auth is cookie-only; the SPA no longer stores session tokens in
  `localStorage`.
- The server derives cookie security, trusted origin checks, and default
  WebAuthn RP settings from `public_base_url`.
- Non-localhost deployments must set `public_base_url` to an `https://...`
  URL; the server now refuses to start otherwise.
- Setting both `tls_cert_file` and `tls_key_file` makes the Go server switch to
  HTTPS via `ListenAndServeTLS` on `addr`.
- If you deploy behind your own TLS terminator or reverse proxy, make sure it
  preserves the original `Host` header so the server's trusted-host checks keep
  working.
- If your reverse proxy forwards explicit paths only (nginx `location`
  blocks, `tailscale serve` mounts, Traefik router rules) instead of
  everything, make sure `/oauth/` is included: the Mastodon OAuth login
  bounces the browser back to `/oauth/mastodon/callback`, and a proxy
  without that path answers 404 itself — the login can never complete.

On first startup with an empty data volume, create the database explicitly:

```bash
docker compose run --rm mentis --create-db
```

After that, normal `docker compose up` works without the flag.

The Compose setup stores the SQLite database and media cache in the bind-mounted host directory `./mentis-data`, mounted at `/data` inside the container.
For remote deployments, either terminate TLS in your own ingress/reverse proxy
or provide `tls_cert_file` + `tls_key_file` to the Go server directly, and set
`public_base_url` to the external `https://...` origin that browsers use.

If you want AI features to work from inside the container, set `[llm] base_url`
in `config.toml` to a reachable endpoint for your LocalAI instance.

**Models**:  
`hf.co/Qwen/Qwen3-Embedding-4B-GGUF:Q4_K_M`  
`hf.co/ggml-org/GLM-OCR-GGUF:Q8_0`

## TODO Bugs
- [ ] If inline upload the uploaded file is added 2 times to the .note-attachments list until reload.
- [x] If the .options-card model is oppened, the .ws-indicator > .ws-dot is red altohugh the ping is changing.
- [x] note-list shortcut keys are not shown properly (z-index)
- [x] links in a note need shortcut support
- [x] If search input focus, and up or down is pressed, it should allow to select a search result and open it via enter. with .search-input and .parent-input 
- [x] Files Attached via drag and drop do not appear in the 'Attachments' section of the note.
- [x] Remove Light Mode, Only Dark Mode is supported.
- [x] Font Color of the Task Note Type > .status-badge is not visible because fontcolor is to dark.
- [x] Click on Note Title should open the note in main view.
- [x] Printer and needs a connection section in settings to show connection status.
- [x] AI API needs a connection section in settings to test connection and show error messages.
- [x] If a print via recipe printer fails, the user should get a notification and after the click the button should show spin.
- [x] VSS shows no connection in the API test, but this should be integrated in SQLite via the `vss` extension and not be a separate service.
- [x] If the Search fails because of missing VSS or Embedding service or similar, the user should get a 500 and not a "No results"
- [x] Go test bug "no usblp device nodes found at [/dev/usb/lp0 /dev/usb/lp1 /dev/usb/lp2]"
- [x] On S3: files that are not in our file list but present in the bucket should be deleted with a button in settings: "Delete Unknown Files"
- [x] Backups must contain media files from S3.
- [x] Recepies need a "Print Recipe" button that prints the recipe via the recipe printer.
- [x] Grocery List needs to round to 2 decimal places.
- [x] Printed Recipes need to use non-metric if metric is not validated
- [x] If cursur in editor or input, ctrl+s should save the note even in edit mode, other hotkeys should be disabled.
- [x] Ingredient categories need to be shown in Grocery List and printed version
- [x] The Shortcut helper modal is long and needs to be able to scroll.
- [x] Tables can become quite wide, we need to add a horizontal scroll to the table in the recipe note type. And we need a light zebra effect to make it easier to read.
- [x] The saving of a recipe takes long becuase the ingredients categoriced but this should happen in a background job and not block the user.
- [x] icons and status in settings modal for jobs
- [x] files with wired MIMES will be uploaded correctly but the upload HTTP request will fail with 502 "STT for file 8 completed with error: unsupported MIME type for STT: image/RAF"
- [x] The Pantry ingredients should not be added to the grocery list as default, they must be added manually via the "Add Pantry Staples" button in the recipe overview.
- [x] Get rid of the auth proxy, rather harden code
- [x] Video inline upload and playback
- [x] Media with OCR and STT jobs, will not be retried if "Re-Index STT Files" or "Re-Index OCR Files" is pressed in the settings. We need aditional buttongs with "Re-Index missing X" and "Re-Index all X" should re-index all files regardless if they have been indexed before or not ("re-index all X" with warning) 
- [x] The .note-attachments audio "Transcribe" button should trigger a new stt job if the file has a failed transciption (not that it should like now just show that it is running if a job is already running), if there is a transcription, it should change to "transcription" button.
- [x] .note-attachments Pictures need like .note-attachments audio has a "Transcribe" button, a "OCR" button that triggers a new ocr job if the file has a failed ocr (not that it should like now just show that it is running if a job is already running), if there is a ocr, it should change to "ocr" button. 


## TODO
- [ ] socratic Questionnaire Mode
- [x] Use multi modal LLM for OCR
- [x] Split STT files into 30s chunks that overlap by 3s and then merge the transcriptions into one file.
- [x] Audio recorder that opens if /recordaudio/[parent ID]/[optional "date"] is opened that will store audio as if the audio was send to the /ingest/audio endpoint. It should start recording as soon as the page opens, store the content in the indexedDB and upload the audio as soon as recording finished or if no connection is possible or failed, retry it on a later time.
- [x] Delete stalled upload chunks after their 12 h timeout (hourly janitor)
- [ ] delete embeddings for deleted notes and files
- [ ] Setup building pipeline
- [ ] UX Improvements
  - [ ] Note Editor
    - [x] Note Types in note create and edit mode should be searchable.
    - [x] Inline note editing (From Child or thread or thread child) — title/body; plugin config stays in the main editor
    - [ ] Autocomplete and predictive text
    - [ ] Brainstorm and Research mode
    - [ ] Fast note creation with LLM parent selection
  - [ ] New Input Methods
    - [x] Create Note from hand written note image via /ingest/handwritten endpoint 
    - [ ] Quick Voice Input
      - [ ] Create Note from Voice Input
      - [ ] Create Note from Audio File
      - [ ] Live Transcription into Editor
      - [x] POST http endpoint to resive audio files (M4A) which will create a Note with the audio file and a transcription if possible. (secure with a secret token in the header)
  - [x] UI General
    - [x] Better Keyboard Shortcuts
      - [x] Unified Keyboard Shortcuts System
      - [x] Any UI function gets mapped to a keyboard shortcut
      - [x] Keyboard shortcuts can be viewed with pressing and holding 'strg', they apread over relevant buttons and locations 
- [ ] better search (by title, path and tags)
  - [ ] Include Flieds in search:
    - [x] embedding should be limited to paragraphs instead of the whole note to make it more accurate. The Avrage match is then calculated which is then used for the search ranking.
    - [x] Note titles
    - [x] Note Paths
    - [x] Note tags
    - [x] Uploaded text files (.txt, .srt, .vtt) should be added to embedding search and SQLite FTS4 search
    - [x] Uploaded text-based pdfs should be added to embedding search and SQLite FTS4 search (scanned/image-only PDFs still need page rendering + OCR)
    - [x] OCR and STT should be added to SQLite FTS4 search.
  - [x] Filter by note type
    - [x] Default exclution: Anything but default notes
    - [x] Include notes types: if '.i' is written in the search bar, allow for selecting multiple note types.
    - [x] Include all note types with '.a'
- [ ] Multi-Device Support
  - [x] Make MentisEterna usable with multiple devices at the same time per user.
  - [x] Create "Sync" via websocket over server as relay to sync Edit Modes between two or more devices.
  - [ ] Secure E2E mode via websocket over server as relay DataChannel and public key exchange via QR code or sharing a code.
  - [ ] Create DeviceTeleport which allows to teleport text and files between devices via websocket over server as relay E2E encrypted.
- [ ] SQLite AES-256 in OFB mode
- [x] Task Overview NoteType: Make "Daily Tasks generation" aware of due dates, priorities and dificulty
- [x] Remove legacy model config (chat/ocr/stt fallbacks)
- [x] Change "Chat AI Models" to tiered models like "Smart Model" and "Small Model"
- [x] Move from Env vars to a toml config file except for secrets like S3 and LocalAI API keys.
- [x] User uploads (including inline uploads) in chunks, verify checksum and resume if connection is lost. Chunking in webworker if possible to keep the UI responsive.
- [x] Upload spinner and stats in the left bottom corner for inline uploads and for attachment uploads a modal with upload progress and stats.
- [x] audio inline playback does not work
- [x] In note edit add "//" to search and add a page link to the note
- [x] Stream Search results, beginn with tags, categories, Title fuzzy matches etc and then stream the embedding based results.
- [x] Add automatic tags in a new "Auto Tags" to the NoteType. 
- [x] Add a tag search mode too the search-input.
- [x] Tag Index Note Type differentiate between auto tags and user tags.
- [x] Connected/Disconnected and ping indicator.
- [x] Websocket for real time updates of notes, jobs and other stuff
- [x] OCR for images and pdfs
- [x] If not selecting or focusing somethign, pressing "u" should open the parent in main.
- [x] speech to text notes
- [x] Refactor code
  - [x] Split NoteTypeRenderer.vue into multiple components for better maintainability.
  - [x] especially note types to see if we can abstract some common logic. 
- [x] Options Page for job list, create backup, logout, register passkey and other settings
  - [x] Re Index, OCR and STT failed once, button in UI with counter.
  - [x] Re Index ingridients category
  - [x] Parallelize re-indexing jobs.
- [x] Server stats in header above ".editor-header > .editor-actions"
- [x] add recipie printer function to help note types to print stuff
- [x] support ~~AsciiDoc~~ and Markdown (with live preview)


## TODO Note Types
- [ ] Jornal Note Type - daily journal with mood tracking, done todo items.
- [ ] Password Note Type - encrypted E2E password storage with password generator.
- [ ] Skill Note Type - for tracking skills, subskills, resources, progress, etc.
  - [ ] Skill Overview Dashboard Note Type - shows all skills, progress, etc.
- [ ] Car refuling log note type
  - [ ] Car refuleling log overview dashboard
- [ ] Gridfinity note type
  - [ ] Gridfinity overview dashboard with search and filter options
- [ ] Wants and wishes note type - has button to add "Today i wanted this", has fields: Acquisition Cost, Operating Expenses per month, Disposal Costs, potential profit per month, Durability in years, Space Requirements in m³
  - [ ] wants and wishes overview dashboard, with Total Cost of Ownership, Total Potential Profit and space requirements.
- [ ] Web Fetcher note type - fetches a webpage and extracts the main content (like mercury parser) and saves it as a note
- [ ] Task Sytem
  - [x] Task note type - title, status, dificulty (from 0 to 10), Fun (from -5 to 5), priority (from 0 to 10), description, due date, time estimation, time used, recurring options
    - [x] SubTasks (Items in a Task Note Type)
      - [x] Add SubTasks
      - [x] LLM Create "SubTasks" from Task Description
  - [x] Task overview dashboard - list all tasks, filter by status, due date, etc. 
    - [ ] Quick add ToDo
  - [x] Daily task list - give 3 random tasks per day
  - [ ] Todays 3 Todos should be printed via the recipe printer. 
- [x] Recipe (with ingredient table)
  - [x] Recipe Overview (dashboard listing all recipe notes, grocery list generation via RPC action)
  - [x] Recipe Note Type must include following fields: Servings, Attention Time, Total Time, grams per serving, kcal per serving, Freezable (boolean)
  - [x] If a recipe has can be pre-cocked, there should be a checkbox in the Recipe Overview to pre-cook the recipe. If true the people ammount is ignored and the pre-cook serving size is used for this recipe when generating the grocery list. 
  - [x] Recipe ingredients must use metric units or pieces with dropdown. Decimal punctuation must be a dot. 
  - [x] Grocery List must recalculate the amounts to best metric unit (e.g. 1500g -> 1.5kg, 0.5l -> 500ml, etc.)
  - [x] Recipie overview Note type: First image in a recipe should be shown as thumbnail in in the Recipe Overview
  - [x] Recipie Note Type: If Empty show a import Recipe via JSON button - also provide the JSON schema
  - [x] Grocery List must be alphabetically sorted and grouped by category (e.g. vegetables, meat, dairy, etc.). using embedding an cosine similarity to these categories.: ["vegetables", "fruit", "meat", "dairy", "fish", "chilled & deli", "frozen", "spices", "beverages", "household", "other"]
  - [x] Print Grocery List and Recipes with a button via a recipe printer.
  - [x] API based Recipe Import instead of frontend import.
  - [x] Add mg to allowed units.
  - [x] Add rating 0 to 10 stars to recipe note type and show it in the recipe overview.
  - [x] Add "prepare" value to ingredients to shows how a ingredient should be prepared (e.g. chopped, sliced, etc.), do not show it in the grocery list. 
  - [x] in the generated grocery list: user should be able to delete, edit and add items.
  - [x] Add a "Pantry Staples" Recipe that is used as a checklist to check if stuff for the hosehold is missing. There should be a extra Button in the Recipe Overview Note Type to print the Pantry Staples checklist via the recipe printer. And we need a modal with all the ingridients of the Pantry Staples recipe that we can select and add them to the current grocery list.
  - [x] The Recipe category must be manually selectable, if it was manually selected it should not be overwritten by the embedding based category.
  - [x] On the Recipe Note Type, there must be a input for how many servings the ingridiants are shown and that will also lead to the adjustment amounts in the print version of the recipe. 
  - [x] On the Recipe Note Type: The ingrediants should manually sortable (order). The manual order must be shown in the recipe web and printed version. If no manual order is set, the ingredients should be sorted by category and then alphabetically.
 
- [x] Home Note Type - Shows latest notes, stats, has "Mind Dump" section for quick note creation.

## TODO MVP
- [x] Pin notes 
- [x] Chat like UI
- [x] Note Types
- [x] Pseudo-Plugins
  - [x] Test harness
- [x] Job system with persistent queue, retry, and frontend panel
  - [x] Job Queue Indicator in sidebar
  - [x] Semantic indexing via job queue
- [x] S3 Media Storage (Encrypted)
- [x] Note linking and backlinking
- [x] tags
  - [x] index note type
- [x] Auto Title Generator
  - [x] LocalAI URL configurable via env var
- [x] Security Review and Auth hardening (single user focus and auth focus, evrything else not a priority)
- [x] Encrypted Backup (AES-256-GCM, automated retention — see [docs/Backups.md](docs/Backups.md))

## Prerequisites

- LocalAI: [Installation Guide](https://localai.io/basics/getting_started/)
- An embedding model (e.g. `text-embedding-ada-002`) and a chat model (e.g. `gpt-3.5-turbo`) loaded in LocalAI
- The `sqlite-vec` loadable extension (`vec0`) installed in the project's `lib/` directory

### Installing the `sqlite-vec` extension in `lib/`

MentisEterna uses the `sqlite-vec` loadable SQLite extension for semantic search.
Please follow the official install instructions for pre-compiled extensions:

- <https://alexgarcia.xyz/sqlite-vec/installation.html#pre-compiled-extensions>

After downloading and extracting the correct pre-compiled extension for your platform, place the extracted `vec0` library into this project's `lib/` directory:

- Linux: `lib/vec0.so`
- macOS: `lib/vec0.dylib`
- Windows: `lib/vec0.dll`

The server loads `vec0` automatically from `lib/`. If you want to keep the extension somewhere else, set `[database] vec_ext_path` in `config.toml` to the directory containing the file.

## S3 Media Storage

MentisEterna supports encrypted file attachments stored on any S3-compatible object storage (AWS S3, MinIO, Backblaze B2, etc.). Files are **AES-256-GCM encrypted** before leaving the server — each file gets its own random 256-bit key. Ciphertext is cached locally and replicated to all configured S3 endpoints.

### Configuration (`config.toml`)

| Setting | Purpose |
|---|---|
| `[media] cache_dir` | Writable directory for local encrypted file cache (e.g. `/var/mentis/cache`); empty disables media |
| `[media] endpoints` | Endpoint definitions (id/bucket/region/endpoint/force_path_style) — see format below |
| `[server] max_upload_bytes` / `max_inline_upload_bytes` | Upload size limits; defaults `67108864` (64 MiB) |
| `[server] max_json_body_bytes` | JSON body limit; default `1048576` |

If `cache_dir` or the endpoints are not configured, the media subsystem is
disabled and a warning is logged at startup. The server still runs — file
upload/download endpoints simply return `503 Service Unavailable`.
Uploaded files are classified server-side from their bytes. Only a small allowlist
of image/audio types is rendered inline; everything else is served as a download.

Per-endpoint API keys are secrets and stay in the environment as
`MEDIA_S3_<ID>_ACCESS_KEY_ID` and `MEDIA_S3_<ID>_SECRET_ACCESS_KEY` (replace
`<ID>` with the endpoint id, upper-cased).

### `[media] endpoints` Format

A list of objects, each describing one S3-compatible endpoint (non-secret
fields only):

```toml
[[media.endpoints]]
id = "primary"
bucket = "my-bucket"
region = "us-east-1"
endpoint = "https://s3.amazonaws.com"
force_path_style = false
```

| Field | Required | Notes |
|---|---|---|
| `id` | Yes | Unique name for this endpoint (e.g. `"primary"`, `"backblaze"`). Must be unique across all endpoints. |
| `bucket` | Yes | S3 bucket name. |
| `region` | No | AWS region. Defaults to `us-east-1` if omitted. |
| `endpoint` | Yes | Base URL of the S3-compatible service. For AWS: `https://s3.amazonaws.com`. For MinIO: `http://localhost:9000`. |
| `force_path_style` | No | Use path-style bucket addressing (`/bucket/key`) instead of virtual-hosted style (`bucket.endpoint/key`). Required for MinIO and many self-hosted S3 services. Defaults to `false`. |

The matching access key and secret key are provided via the environment
(`MEDIA_S3_PRIMARY_ACCESS_KEY_ID` / `MEDIA_S3_PRIMARY_SECRET_ACCESS_KEY` for the
endpoint above).

### Multiple Endpoints (Replication)

You can configure multiple endpoints for redundancy. Files are uploaded to **all** endpoints simultaneously, and the `repair_replicas` background job (sweeps every 30m) heals any replicas that failed during upload:

```toml
[[media.endpoints]]
id = "aws-primary"
bucket = "mentis-files"
region = "us-east-1"
endpoint = "https://s3.amazonaws.com"
force_path_style = false

[[media.endpoints]]
id = "backblaze-backup"
bucket = "mentis-backup"
region = "us-west-004"
endpoint = "https://s3.us-west-004.backblazeb2.com"
force_path_style = true
```

With the corresponding secrets exported:
`MEDIA_S3_AWS_PRIMARY_ACCESS_KEY_ID`/`MEDIA_S3_AWS_PRIMARY_SECRET_ACCESS_KEY` and
`MEDIA_S3_BACKBLAZE_BACKUP_ACCESS_KEY_ID`/`MEDIA_S3_BACKBLAZE_BACKUP_SECRET_ACCESS_KEY`.

### Encryption Details

- **Algorithm**: AES-256-GCM (chunked mode, 1 MiB chunks)
- **Key**: Random 256-bit key generated per file (via `crypto/rand`)
- **Nonce**: Random 12-byte base nonce per file, with chunk index XOR'd for each chunk
- **File format**: `MEF1` magic bytes → version byte → chunk size → [plain_len | ciphertext]...
- Keys and nonces are stored in the `files` table alongside the ciphertext SHA-256 hash

### Media Background Jobs

The media subsystem registers these cron jobs:

| Job | Schedule | Purpose |
|---|---|---|
| `repair_replicas` | `@every 30m` | Sweeps for files with failed replicas and retries upload |
| `cleanup_pending_inline` | `@every 1h` | Finalizes inline files whose parent note was confirmed |

### Example: MinIO for Local Development

```toml
# config.toml
[media]
cache_dir = "/tmp/mentis-media-cache"
[[media.endpoints]]
id = "minio"
bucket = "mentis"
endpoint = "http://localhost:9000"
force_path_style = true
```

```bash
# secrets stay in the environment
export MEDIA_S3_MINIO_ACCESS_KEY_ID="minioadmin"
export MEDIA_S3_MINIO_SECRET_ACCESS_KEY="minioadmin"
```

## Thermal Receipt Printer

For printing recipes (and other note types) on a thermal receipt printer, the server uses raw USB bulk transfers via Linux usbdevfs (`/dev/bus/usb/BBB/DDD`). This is the same path as Python's `escpos.printer.Usb(vendor, product)` — **no usblp kernel module required**.

Text is emitted as ESC/POS code table `PC437` (`ESC t 0`) by default, which matches TM-T88III-compatible printers and works for German umlauts like `Ä Ö Ü ä ö ü`. Override this with `[printer] codepage` in `config.toml` if your printer expects another table (for example `wpc1252`).

### Configuration (`[printer]` in `config.toml`)

| Setting | Default | Purpose |
|---|---|---|
| `usb_id` | (none — raw USB disabled) | Combined USB vendor:product ID in hex, e.g. `08a6:003d` for Epson TM-T88III |
| `device` | (auto-detect) | Explicit device path, e.g. `/dev/usb/lp0` — bypasses USB ID discovery |
| `codepage` | `pc437` | ESC/POS text code page override. Supported values: `pc437`, `tm-t88iii`, `wpc1252` |

### Discovery order

1. If `[printer] device` is set, open that device node directly (usblp path).
2. Else try `/dev/usb/lp*` device nodes (usblp kernel module).
3. Else if `[printer] usb_id` is set, scan `/sys/bus/usb/devices/` for a device matching the given vendor:product ID and use raw USB bulk transfers.

### Common printer IDs

| Printer | VID | PID |
|---|---|---|
| Epson TM-T88III | `08a6` | `003d` |
| Epson TM-T88IV | `04b8` | `0202` |

## Testing

Use the standard suite for a fast cross-project regression check and the full
suite before shipping:

```bash
make test-standard  # focused Go, Jest, and extension tests; enforced below 3 seconds
make test-standard-warmup  # optional cold-cache build/test warm-up
make test           # alias for test-standard
make test-full      # make check plus both real-Chromium E2E suites
```

The standard runner uses bounded parallel groups and exact file/test-count
validation, kills hung process trees at the deadline, and prints bounded
head/tail output only on failure. Its manifest and process runner live under
`scripts/lib/`; `scripts/test-standard-runner.test.mjs` tests the infrastructure
itself. Update the pinned files and counts deliberately when adding or removing
tests; new extension files are detected as manifest drift, and excessive output
fails explicitly rather than validating a truncated log. The full target finishes
`make check` before starting either Chromium E2E suite, including under parallel
make. CI runs `make test-standard-warmup` before
the standard suite to keep cold test-binary compilation out of the timing budget;
the same optional warm-up is available locally.

### Real-printer tests

Real-printer tests are gated behind `PRINT_TEST=1` to avoid accidental printing:

```bash
PRINT_TEST=1 go test ./pkg/printer/ -run TestSmokePrint -v
```

## Database Backups

The SQLite database is backed up to S3 every 12 hours using **AES-256-GCM** encryption. Snapshots use the SQLite Online Backup API, so they're safe and consistent even while the database is being actively written to.

**Automated retention** cleans up old backups every 24 hours:

| Window | Rule |
|---|---|
| Last 7 days | Max 3 per day (newest) |
| 7 days – 3 months | 1 per week (newest) |
| 3 months – 5 years | 1 per month (newest) |
| Older than 5 years | Deleted |

On-demand backup and purge can be triggered via `POST /backup/trigger` and `POST /backup/purge`. Restore with:

```bash
go run ./cmd/restore/ backups/mentis-2026-07-22T03-00-05.db.enc mentis_restored.db
```

Full documentation: [`docs/Backups.md`](docs/Backups.md).

## Audio Ingestion (`POST /ingest/audio`)

External recorders can push an audio file (e.g. M4A) over HTTP and have it stored as a note with a transcription. The endpoint creates a `standard` note, attaches the uploaded file, then queues a background job that runs the existing STT pipeline and appends the transcript **to the note body**.

The endpoint bypasses session/cookie auth; it is instead secured by a secret token sent as `Authorization: Bearer <token>`.

The optional `high_private` form field marks the created note as highly private. It is stored atomically with the note before the STT job is queued, so remote AI providers never receive the recording or its transcript. Omit it or set it to `false` for the default non-private behavior.

### Configuration

Set the secret token in the environment before starting the server (there is no `config.toml` field):

```bash
export INGEST_TOKEN=your-secret-token
INGEST_TOKEN=your-secret-token go run ./cmd/server/
```

If `INGEST_TOKEN` is not set, the endpoint returns `503`. STT must also be configured (a `[llm]` STT backend and `[media] cache_dir` / endpoints); otherwise the endpoint returns `503`.

### Usage

```bash
curl -s -X POST http://localhost:8080/ingest/audio \
  -H "Authorization: Bearer your-secret-token" \
  -F "file=@clip.m4a" \
  -F "title=My recording"
```

Parent and date-prefix variants (parent via path instead of the `parent_id` form field; the path value wins if both are supplied):

```bash
# Create the note under parent note 39
curl -s -X POST http://localhost:8080/ingest/audio/39 \
  -H "Authorization: Bearer your-secret-token" \
  -F "file=@clip.m4a"

# Same, plus the STT-generated title becomes "DD-MM-YY: <title>" (ingest date)
curl -s -X POST http://localhost:8080/ingest/audio/39/date \
  -H "Authorization: Bearer your-secret-token" \
  -F "file=@clip.m4a"
```

| Form field | Required | Notes |
|---|---|---|
| `file` | yes | The audio file (M4A detected as `audio/mp4`; other audio types accepted via `IsSTTable`). Non-audio files are rejected with `415`. |
| `title` | no | Note title; falls back to the filename (extension stripped), or `"Audio note"`. |
| `parent_id` | no | Integer ID of the parent note; invalid values are rejected with `400`. Equivalent to the `{parent_id}` path segment. |
| `high_private` | no | Boolean (`true`/`false`, or `1`/`0`); defaults to `false`. `true` prevents remote AI providers from receiving the note content. Invalid values are rejected with `400`. |

**Response** (`201 Created`): a JSON object with:

```json
{
  "note": { "id": 42, "title": "My recording", "parent_id": null, "type": "standard", "body": "", "attachments": [...] },
  "file": { "id": 7, "filename": "clip.m4a", "mime_type": "audio/mp4", "is_audio": true, "url": "/file/42/7" },
  "results": {}
}
```

**Status codes:**

| Code | Meaning |
|---|---|
| `201` | Note + attachment created; STT queued |
| `401` | Missing or wrong bearer token |
| `503` | Ingest not configured (`INGEST_TOKEN` unset) or STT/media unavailable |
| `405` | Non-`POST` method |
| `415` | Uploaded file is not a supported audio type |
| `400` | No `file` field, or invalid `parent_id` |
| `404` | Unknown path flag (only `date` is supported after the parent ID) |
| `413` | Upload exceeds the configured size limit (`[server] max_upload_bytes`) |

The transcript is appended to the note body **and** indexed in the file STT store (`files_stt` / `vss_files_stt`), reusing the existing STT pipeline (`RunSTTForFile` → `appendNoteTranscript` → `enqueueSTTEmbedding`). If STT fails, `files_stt.error` is set and the note body is left unchanged; the job is not retried.

## Web Clipper (`POST /ingest/web`)

The dependency-free Chrome/Firefox extension in [`browser-extension/`](browser-extension/README.md) saves a selection or readable page as a `standard` note with an `[Open original]` source link and a `web-clip` tag. The toolbar captures the selection first (falling back to page text); context menus force page or selection capture. Optional settings cover the parent note, tags, and opening the saved note.

The endpoint uses the same `INGEST_TOKEN` bearer secret as the other ingest routes. The browser sends captured text; the server never fetches the source URL, so browser-authenticated pages work without adding a server-side fetch path. Creation reuses `createNoteCore` for tags, embeddings, configured auto-tagging, and live notifications.

```bash
make build-ext  # outputs browser-extension/dist/{chrome,firefox}
```

See the [extension README](browser-extension/README.md) for installation, settings, the JSON contract, limits, and privacy considerations. New clips are not automatically marked `high_private`.

## Creating Custom Note Types

Note types are plugin-based. Each type lives in `pkg/notetype/<name>/` and implements the `Plugin` interface plus optional **capability interfaces** that tell the server what the plugin can do. The server discovers and initializes all plugins automatically at startup.

### The capability model

Every plugin must implement the `Plugin` base interface. Capabilities are declared in the `Manifest` and enforced at startup:

| Interface | Purpose | When called |
|---|---|---|
| `Plugin` (required) | ID, schema, manifest, cron | Registration + request lifecycle |
| `ConfigValidator` | Validate persisted config before save | Before note create/update |
| `ConfigSaver` | Persist config within a transaction | Inside the note save transaction |
| `ConfigLoader` | Load persisted config as raw JSON | Note detail responses |
| `ViewBuilder` | Build computed/derived view data | Note detail responses |
| `ActionHandler` | Execute RPC actions | `POST /notes/:id/actions/:actionID` |

**Capability declaration is mandatory**: if a plugin's `Manifest` declares `HasConfig=true`, the plugin MUST implement `ConfigValidator`, `ConfigSaver`, and `ConfigLoader`. Similarly for `HasView` (→ `ViewBuilder`) and `HasActions` (→ `ActionHandler`). The server validates this at startup and will `log.Fatal` on mismatch.

The server inspects which interfaces a plugin implements and populates `plugin.config` (from `ConfigLoader`) and `plugin.view` (from `ViewBuilder`) on note detail responses. Actions declared in the `Manifest` are automatically exposed.

### Quick Start

1. **Create your package** at `pkg/notetype/yourtype/yourtype.go`.

2. **Implement the `Plugin` interface**:

```go
package yourtype

import (
    "context"
    "database/sql"
    "encoding/json"
    "fmt"

    "github.com/i5heu/MentisEterna/pkg/notetype"
)

func init() { notetype.Register(&YourPlugin{}) }

type YourPlugin struct{}

func (p *YourPlugin) ID() string { return "yourtype" }

func (p *YourPlugin) InitSchema(db *sql.DB) error {
    _, err := db.Exec(`
        CREATE TABLE IF NOT EXISTS ct_yourtype_items (
            id      INTEGER PRIMARY KEY AUTOINCREMENT,
            note_id INTEGER NOT NULL,
            label   TEXT    NOT NULL DEFAULT '',
            FOREIGN KEY(note_id) REFERENCES notes(id) ON DELETE CASCADE
        )
    `)
    return err
}

func (p *YourPlugin) Manifest() notetype.Manifest {
    return notetype.Manifest{
        ID:            "yourtype",
        Label:         "Your Type",
        Description:   "A custom note type for ...",
        Category:      "General",
        SortOrder:     500,
        DefaultConfig: json.RawMessage(`{"items":[]}`),
        Editor:        notetype.EditorMeta{Mode: "custom", Schema: json.RawMessage(`[{"$formkit":"list","name":"items","children":[{"$formkit":"text","name":"label","label":"Item"}]}]`)},
        Viewer:        notetype.ViewerMeta{Mode: "custom"},
        HasConfig:     true,
        HasView:       false,
        HasActions:    false,
    }
}

func (p *YourPlugin) CronJobs() []notetype.CronJob {
    return nil
}
```

3. **Add the capability interfaces** your plugin needs:

```go
// ValidateConfig — validates config before save.
func (p *YourPlugin) ValidateConfig(payload json.RawMessage) error {
    if len(payload) == 0 {
        return nil
    }
    var pl struct {
        Items []struct {
            Label string `json:"label"`
        } `json:"items"`
    }
    if err := json.Unmarshal(payload, &pl); err != nil {
        return err
    }
    for i, item := range pl.Items {
        if item.Label == "" {
            return fmt.Errorf("yourtype: item %d: label is required", i+1)
        }
    }
    return nil
}

// SaveConfig — persists config inside the note transaction.
func (p *YourPlugin) SaveConfig(ctx context.Context, tx *sql.Tx, userID int, noteID int64, config json.RawMessage) error {
    var pl struct {
        Items []struct {
            Label string `json:"label"`
        } `json:"items"`
    }
    if err := json.Unmarshal(config, &pl); err != nil {
        return err
    }
    // Delete old rows, then insert new ones (SQLite FK-safe pattern).
    if _, err := tx.Exec(`DELETE FROM ct_yourtype_items WHERE note_id = ?`, noteID); err != nil {
        return err
    }
    for _, item := range pl.Items {
        if _, err := tx.Exec(
            `INSERT INTO ct_yourtype_items (note_id, label) VALUES (?, ?)`,
            noteID, item.Label,
        ); err != nil {
            return err
        }
    }
    return nil
}

// LoadConfig — loads config for note detail responses.
func (p *YourPlugin) LoadConfig(ctx context.Context, db *sql.DB, userID int, noteID int64) (json.RawMessage, error) {
    rows, err := db.Query(`SELECT id, label FROM ct_yourtype_items WHERE note_id = ? ORDER BY id`, noteID)
    if err != nil {
        return nil, err
    }
    defer rows.Close()
    type item struct {
        ID    int64  `json:"id"`
        Label string `json:"label"`
    }
    items := []item{}
    for rows.Next() {
        var it item
        if err := rows.Scan(&it.ID, &it.Label); err != nil {
            return nil, err
        }
        items = append(items, it)
    }
    if err := rows.Err(); err != nil {
        return nil, err
    }
    return json.Marshal(map[string]any{"items": items})
}

// ViewBuilder — optional: build computed view data (dashboards, aggregations, etc.).
// func (p *YourPlugin) BuildView(ctx context.Context, db *sql.DB, userID int, noteID int64) (any, error) { ... }

// ActionHandler — optional: handle RPC actions declared in the Manifest.
// func (p *YourPlugin) HandleAction(ctx context.Context, db *sql.DB, userID int, noteID int64, actionID string, params json.RawMessage) (any, error) { ... }
```

**Only implement the capability interfaces your plugin actually needs**, and ensure your `Manifest` capability flags match what you implement.

4. **Register in the builtins package** — add a blank import to `pkg/notetype/builtins/builtins.go`:

```go
import (
    _ "github.com/i5heu/MentisEterna/pkg/notetype/yourtype"
)
```

No changes to `cmd/server/main.go` are needed — it already imports the `builtins` package.

5. **Add frontend rendering** — create a Vue component at `frontend/src/note-types/yourtype/YourTypeNoteType.vue` that accepts the standard props contract (`note`, `token`, `editing`, `customData`, `uiSchema`) and emits `update:customData` when the user edits data. Add a barrel file `frontend/src/note-types/yourtype/index.js` that re-exports the component. See existing components in `frontend/src/note-types/recipe/` and `frontend/src/note-types/example/` for reference implementations.

6. **Register in the note-type registry** — add an entry to `frontend/src/note-types/registry.js`:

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

### Testing Your Plugin

Every plugin gets a **free test battery** via `pkg/notetype/plugintest/`. Create a single test file:

```go
// pkg/notetype/yourtype/yourtype_test.go
package yourtype

import (
    "testing"
    "github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

func TestYourPlugin(t *testing.T) {
    plugintest.Run(t, &YourPlugin{}, plugintest.TestData{
        ValidPayload:   `{"things":[{"name":"Foo"}]}`,
        InvalidPayload: `{"things":[{"name":""}]}`,
    })
}
```

This runs multiple sub-tests automatically:

| Sub-test | What it verifies |
|---|---|
| `ID_NotEmpty` | Plugin ID is non-empty |
| `Registry` | Plugin is findable in the global registry |
| `ID_Uniqueness` | No two plugins share the same ID |
| `InitSchema_Idempotent` | Calling `InitSchema` twice does not error |
| `InitSchema_AfterNotesTable` | Schema works when the `notes` table already exists |
| `CronJobs_NoPanic` | All cron jobs have non-empty schedules and non-nil tasks |
| `Manifest` | Manifest ID matches plugin ID, all fields valid |
| `Config_RoundTrip` | ValidateConfig → SaveConfig → LoadConfig → ValidateConfig |
| `View_Builder` | BuildView returns JSON-serializable data |
| `Action_Handler` | Each declared action dispatches without panicking |

Capability-specific tests gracefully skip if the plugin doesn't implement the corresponding interface.

**Key check — config shape consistency**: The `Config_RoundTrip` test calls `SaveConfig` → `LoadConfig` → `ValidateConfig`. If the loaded config fails validation, the test fails.

**Helper functions** for writing additional custom tests:

```go
func TestMyCustomBehavior(t *testing.T) {
    d := plugintest.DB(t, &YourPlugin{})       // in-memory DB with notes + plugin schema
    noteID := plugintest.CreateNote(t, d, "My Note", &YourPlugin{})
    // ... your assertions here ...
}
```

### Interface Reference

#### `Plugin` (required base)

| Method | When Called | Purpose |
|---|---|---|
| `ID()` | Registration | Unique short name (e.g. `"recipe"`) |
| `InitSchema(db)` | Server startup | Create `ct_<id>_*` tables |
| `Manifest()` | Server startup + API | Static type metadata for catalog and capability checks |
| `CronJobs()` | Server startup | Background tasks with cron schedules |

#### Capability interfaces (optional, but must match manifest flags)

| Interface | Method | Purpose |
|---|---|---|
| `ConfigValidator` | `ValidateConfig(payload)` | Validate config before save |
| `ConfigSaver` | `SaveConfig(ctx, tx, userID, noteID, config)` | Persist config in transaction |
| `ConfigLoader` | `LoadConfig(ctx, db, userID, noteID)` | Load config for `plugin.config` on note detail |
| `ViewBuilder` | `BuildView(ctx, db, userID, noteID)` | Build computed view for `plugin.view` on note detail |
| `ActionHandler` | `HandleAction(ctx, db, userID, noteID, actionID, params)` | Execute RPC actions declared in Manifest |

### API Routes for Note Types

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/note-types` | Catalog of all note types (includes `standard`) |
| `GET` | `/notes/:id` | Note detail with `plugin.config` and `plugin.view` |
| `POST` | `/notes/:id/actions/:actionID` | Execute a plugin action |

### Conventions

- **Table names**: Always prefix with `ct_<pluginID>_` (e.g. `ct_recipe_ingredients`).
- **Foreign keys**: Always reference `notes(id) ON DELETE CASCADE` so cleanup is automatic.
- **Upserts**: SQLite doesn't support `INSERT OR REPLACE` cleanly with foreign keys. Delete first, then insert.
- **Config shape consistency**: `ValidateConfig`, `SaveConfig`, and `LoadConfig` must all use the same JSON structure (wrap arrays in an object — e.g. `{"ingredients": [...]}` not `[...]`).
- **Config vs View**: Config is what the user edits and you persist. View is derived/computed data (dashboards, aggregations). Keep them separate — `ConfigLoader` returns config, `ViewBuilder` returns view.
- **Cron schedules**: Supports `@every 1h`, `@daily`, `@hourly`. The scheduler is lightweight — for full cron expressions, swap in `robfig/cron/v3`.
- **❌ NEVER store plugin config or data in the note body (`updates` table)**. The note body is for user-written markdown content only. Plugin configuration and data MUST live in dedicated plugin tables (`ct_<pluginID>_*`). Always create proper tables via `InitSchema` and persist through `SaveConfig`.

### Using the Job System

Background work — cron tasks, one-shot operations, anything that should survive restarts — runs through the **job system** (`internal/jobs/`). Every job is persisted in SQLite, retried on failure, and visible in the frontend's job queue panel.

#### Cron Jobs (Scheduled)

Return them from `CronJobs()`. The server picks them up automatically:

```go
func (p *YourPlugin) CronJobs() []notetype.CronJob {
    return []notetype.CronJob{{
        Name:     "weekly_cleanup",
        Schedule: "@daily",   // @every 1h, @daily, @hourly
        Task: func(db *sql.DB, payload []byte) (string, error) {
            // payload is always nil for cron-triggered runs.
            n, err := db.Exec(`DELETE FROM ct_yourtype_stale WHERE ...`)
            if err != nil {
                return "", err
            }
            rows, _ := n.RowsAffected()
            return fmt.Sprintf("Cleaned up %d stale rows", rows), nil
        },
    }}
}
```

**Task signature**: `func(db *sql.DB, payload []byte) (string, error)`
- `db` — the database handle (use this, not a captured closure variable).
- `payload` — `nil` for cron jobs; JSON bytes for ad-hoc jobs.
- Returns a human-readable result string (stored in `job_runs.result`) or an error.

Every cron-triggered run creates a row in `job_runs` with a status: `planned` → `running` → `done` (or `errored`). Failed runs are retryable from the frontend.

#### Ad-Hoc Jobs (On-Demand)

For work triggered by user actions or RPC calls, enqueue a job at runtime.

**Register** the job definition once (e.g. in your `init()` or an action handler). Plugins register through the server's `ActionHandler` pattern — see the internal VSS indexing job for a pattern, or use `RegisterPluginActionHandler` and call the server's jobManager:

```go
// In your plugin action handler:
func handleGenerateReport(db *sql.DB, noteID int64, _ string, _ json.RawMessage) (any, error) {
    // Enqueue a one-shot job. The caller needs a reference to the Manager,
    // which is available on the Server struct. For now, ad-hoc jobs are
    // best registered via action handlers that receive *sql.DB.
    //
    // Future: the Manager will be exposed through a registry similar to
    // RegisterPluginActionHandler. In the meantime, cron-based jobs cover
    // the majority of use cases.
    return map[string]string{"status": "enqueued"}, nil
}
```

#### Job Visibility

All job runs appear in the **frontend sidebar panel** (`JobQueue.vue`):

- ⚙ icon with a badge showing the count of `planned` + `running` jobs.
- Clicking opens a dropdown listing the 50 most recent runs.
- Each row shows: status icon (⏳⟳✓✗⊘), plugin/job name, timestamp, result or error.
- **Errored** and **cancelled** runs have a ↻ retry button.

#### API Endpoints

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/jobs` | List last 50 runs + `pending_count` |
| `POST` | `/jobs/:id/retry` | Re-queue an errored/cancelled run |
| `POST` | `/jobs/:id/cancel` | Cancel a planned (not-yet-running) job |

#### Architecture

```
┌──────────┐    ┌──────────┐    ┌──────────┐
│ Scheduler │───▶│  Queue   │───▶│  Worker  │───▶ job task
│ (ticks)  │    │ (SQLite) │    │  (2 by   │
└──────────┘    └──────────┘    │  default) │
                                └──────────┘
                                      │
                                 ┌────▼──────┐
                                 │ job_runs   │
                                 │ (history)  │
                                 └────────────┘
```

**Key guarantees**:
- **Atomic dequeue** — Workers claim jobs via compare-and-swap (`UPDATE WHERE id=? AND status='planned'`). SQLite serializes writes, so no two workers ever grab the same job.
- **Zombie recovery** — On startup, any job stuck in `running` (from a crashed server) is reset to `planned` so it re-executes.
- **Data retention** — A built-in `@daily` janitor deletes job runs older than 30 days, preventing unbounded table growth.
- **WAL + busy timeout** — The DB opens with `_journal_mode=WAL&_busy_timeout=5000` so concurrent worker writes don't fail with `database is locked`.

### Existing Plugins (Reference)

| Plugin | ID | Directory | Features | Capabilities |
|---|---|---|---|---|
| Example | `example` | `pkg/notetype/example/` | Minimal checklist — use as a starting point | ConfigValidator, ConfigSaver, ConfigLoader |
| Recipe | `recipe` | `pkg/notetype/recipe/` | Ingredient table with name/amount/unit + metadata fields | ConfigValidator, ConfigSaver, ConfigLoader |
| Recipe Overview | `recipe_overview` | `pkg/notetype/recipeoverview/` | Dashboard listing all recipe notes, grocery list generation via RPC action | ViewBuilder, ActionHandler |
| Index | `index` | `pkg/notetype/index/` | Tag-based note index (global or local scope) | ConfigValidator, ConfigSaver, ConfigLoader, ViewBuilder |

## Design

Color Palette:

<div style="background:#01101f;color:#fff;padding:10px;border-radius:6px;max-width:420px;margin:8px 0;">Abyssal Navy — <strong style="margin-left:8px">#01101f</strong></div>

<div style="background:#6d9484;color:#fff;padding:10px;border-radius:6px;max-width:420px;margin:8px 0;">Sage Teal — <strong style="margin-left:8px">#6d9484</strong></div>

<div style="background:#ffbf59;color:#111;padding:10px;border-radius:6px;max-width:420px;margin:8px 0;">Warm Amber — <strong style="margin-left:8px">#ffbf59</strong></div>

<div style="background:#bf0604;color:#fff;padding:10px;border-radius:6px;max-width:420px;margin:8px 0;">Crimson Flame — <strong style="margin-left:8px">#bf0604</strong></div>

<div style="background:#960c05;color:#fff;padding:10px;border-radius:6px;max-width:420px;margin:8px 0;">Blood Garnet — <strong style="margin-left:8px">#960c05</strong></div>
