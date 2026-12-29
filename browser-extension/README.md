# MentisEterna Web Clipper

A dependency-free Chrome/Firefox MV3 extension that saves a page selection or readable page text as a standard MentisEterna note.

## What it captures

- Toolbar click: the current selection, or readable page text when the selection is empty.
- Right-click **Save page to MentisEterna**: full-page capture, ignoring any selection.
- Right-click **Save selection to MentisEterna**: selection only; an empty selection is an error.
- Page title, absolute http(s) source URL, optional parent note ID, and optional comma-separated tags.
- Every clip receives the `web-clip` tag. The note body starts with `[Open original](<source URL>)`.

The content script prefers `article`, `main`, and `role=main`, then uses a small text-length/link-density readability heuristic measured in one DOM traversal. It removes scripts, styles, navigation, forms, hidden elements, and other non-content blocks, while preserving line breaks and indentation in `pre`/`textarea` content. This is deliberately a lightweight extractor, not a full Mozilla Readability port; use selection capture when exact boundaries matter. Only text is captured, not page HTML, scripts, or images. Context-menu selection capture also works inside iframes.

The browser sends the captured text to the server. The server **does not fetch the source URL**, so pages behind your browser login work and the endpoint adds no server-side fetch/SSRF path.

## Server setup

Set the same ingest secret used by the audio and handwritten ingest routes before starting MentisEterna:

```bash
export INGEST_TOKEN='replace-with-a-long-random-secret'
go run ./cmd/server/
```

No TOML change is required. If `INGEST_TOKEN` is unset, `POST /ingest/web` returns `503`. Use HTTPS outside a trusted local machine; plain HTTP exposes both the bearer token and clipped content in transit.

## Build the browser packages

From the repository root:

```bash
make build-ext
# equivalent: node browser-extension/scripts/package.mjs
```

This creates:

```text
browser-extension/dist/chrome/manifest.json
browser-extension/dist/firefox/manifest.json
```

`dist/` is generated and gitignored. The packaging step uses only Node's standard library.

## Install in Chrome

1. Open `chrome://extensions`.
2. Enable **Developer mode**.
3. Choose **Load unpacked** and select `browser-extension/dist/chrome`.
4. Open the extension's **Extension options** and configure it as described below.

For development without packaging, the repository's `browser-extension/` directory itself is also a valid Chrome unpacked-extension root.

## Install temporarily in Firefox

1. Open `about:debugging#/runtime/this-firefox`.
2. Choose **Load Temporary Add-on**.
3. Select `browser-extension/dist/firefox/manifest.json`.
4. Open the extension's preferences/options and configure it.

Temporary add-ons are removed when Firefox restarts. Permanent installation requires Firefox-signed distribution or an enterprise policy; this repository does not publish a signed add-on.

## Settings

- **Server URL**: the app origin, such as `https://notes.example.com` or `http://192.168.1.20:8080`. No path, query, or fragment.
- **Ingest token**: the server's `INGEST_TOKEN` value. It is stored in extension-local storage in this browser profile, not in the note database or source code.
- **Parent note ID** (optional): the numeric note ID from the app's `/note/<id>` URL. Leave empty for a root note.
- **Tags** (optional): comma-separated; normalized case-insensitively and deduplicated.
- **Open the note after saving**: enabled by default.

The extension needs host access to http/https pages for content capture and to your configured app origin for background delivery. All networking happens in the background worker, never in the page's content script. Cookies are omitted; authentication uses only the ingest bearer token.

If capture or delivery fails, the toolbar badge shows `!` and the error is saved for the options page. Configuration, authentication, and network failures also open that page automatically; selection and extraction errors do not steal focus. Once the server has returned `201`, a failure to open the new tab is only a warning and never marks the clip as failed, so retrying cannot be triggered by navigation alone. Pages where the browser forbids content scripts (for example browser-internal pages) cannot be clipped. If an already-open tab was loaded before extension installation, reload it; the worker also attempts on-demand script injection into the target frame.

## HTTP API

```bash
curl -X POST https://notes.example.com/ingest/web \
  -H "Authorization: Bearer $INGEST_TOKEN" \
  -H "Content-Type: application/json" \
  --data '{
    "title": "Example article",
    "url": "https://example.com/article",
    "content": "Captured plain text",
    "parent_id": 42,
    "tags": ["reading", "research"]
  }'
```

| Field | Required | Behavior |
|---|---|---|
| `title` | no | Whitespace-collapsed and capped at 300 Unicode code points; blank becomes `Web clip`. |
| `url` | yes | Absolute http(s), at most 2048 code points; credentials, whitespace/control characters, and angle brackets are rejected. |
| `content` | yes | Plain text; line endings normalized and content capped at 100,000 code points with a visible truncation notice. |
| `parent_id` | no | Positive ID of an existing note; invalid or missing parents return `400`. |
| `tags` | no | Normalized and deduplicated; `web-clip` is added by the server. |

Success returns `201` with the same `NoteDetail` shape as `POST /notes`. The type is always `standard`; clients cannot choose another type or plugin config. Creation uses `createNoteCore`, so tags, embedding indexing, configured auto-tagging, and live `notes.changed` notification follow the normal note-creation path. Those background side effects are asynchronous; `201` means the note transaction committed.

Errors use plain text: `400` invalid input, `401` missing/wrong token, `405` non-POST, `413` beyond the configured JSON body limit, and `503` when ingest is not configured. Responses carry `Cache-Control: no-store`.

## Privacy and content limits

- New clips are **not** marked `high_private`; the endpoint does not expose that flag. If auto-tagging or other note-content LLM processing is configured, review its routing before clipping sensitive pages.
- Clipped text is stored after line-ending normalization, outer-edge whitespace trimming, and length capping. Whitespace inside `pre`/`textarea` blocks is preserved; only the outer edges of the whole capture are trimmed. Markdown characters already present in page text may be interpreted by the app's markdown renderer; raw HTML capture is not performed, and the app renders note markdown with raw HTML disabled.
- The extension stores its token in browser extension-local storage. Anyone who can read that browser profile may be able to extract it; use a dedicated secret and protect the profile.

## Development

```bash
make test-ext       # 46 dependency-free node:test cases
make check-ext      # syntax, manifests, references, gitignore/tracking guard
make build-ext      # package both browsers
make e2e-ext        # real Chromium: options UI + page/top-frame/iframe capture + API verification
```

Test discovery is recursive (`tests/**/*.test.js`), matching the standard
suite's manifest inventory.

During local development before new files are staged, the integrity script can be run as `node browser-extension/scripts/check.mjs --allow-untracked`. CI runs it without that flag, so every extension file must be tracked by git.
