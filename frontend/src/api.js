async function request(path, options = {}) {
    const res = await fetch(path, {
        credentials: "include",
        ...options,
    });
    if (res.status === 401) {
        window.dispatchEvent(new CustomEvent("auth:unauthorized"));
        throw new Error("unauthorized");
    }
    if (!res.ok) {
        const text = await res.text();
        throw new Error(text.trim() || `HTTP ${res.status}`);
    }
    if (res.status === 204) return null;
    return res.json();
}

function authHeaders(_token) {
    return {
        "Content-Type": "application/json",
    };
}

export async function login(username, password) {
    return request("/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username, password }),
    });
}

export async function fetchSession() {
    return request("/session");
}

export async function logout() {
    return request("/logout", {
        method: "POST",
    });
}

export async function fetchNotes(token) {
    return request("/notes", { headers: authHeaders(token) });
}

export async function fetchNote(token, id) {
    return request(`/notes/${id}`, { headers: authHeaders(token) });
}

export async function createNote(
    token,
    title,
    body,
    parentId,
    type,
    customData,
    tags,
) {
    return request("/notes", {
        method: "POST",
        headers: authHeaders(token),
        body: JSON.stringify({
            title,
            body,
            parent_id: parentId ?? null,
            type: type || "standard",
            custom_data: customData || null,
            tags: tags || [],
        }),
    });
}

export async function updateNote(
    token,
    id,
    title,
    body,
    parentId,
    type,
    customData,
    tags,
) {
    return request(`/notes/${id}`, {
        method: "PUT",
        headers: authHeaders(token),
        body: JSON.stringify({
            title,
            body,
            parent_id: parentId ?? null,
            type: type || "standard",
            custom_data: customData || null,
            tags: tags || [],
        }),
    });
}

export async function updateNoteContent(token, id, title, body) {
    return request(`/notes/${id}`, {
        method: "PATCH",
        headers: authHeaders(token),
        body: JSON.stringify({ title, body }),
    });
}

export async function deleteNote(token, id) {
    return request(`/notes/${id}`, {
        method: "DELETE",
        headers: authHeaders(token),
    });
}

export async function fetchNoteHistory(token, id) {
    return request(`/notes/${id}/history`, { headers: authHeaders(token) });
}

export async function fetchChildren(token, id) {
    return request(`/notes/${id}/children`, { headers: authHeaders(token) });
}

export async function fetchAncestors(token, id) {
    return request(`/notes/${id}/ancestors`, { headers: authHeaders(token) });
}

function buildSearchParams(query, options = {}) {
    const params = new URLSearchParams({ q: query });
    const types = Array.isArray(options.types)
        ? [
              ...new Set(
                  options.types.map((t) => String(t).trim()).filter(Boolean),
              ),
          ]
        : null;
    if (types && types.length > 0) {
        params.set("types", types.join(","));
    }
    if (options.stream) {
        params.set("stream", "1");
    }
    if (options.tagOnly) {
        params.set("tag_only", "1");
    }
    return params;
}

export async function streamSearchNotes(token, query, options = {}) {
    const params = buildSearchParams(query, { ...options, stream: true });
    const res = await fetch(`/notes/search?${params.toString()}`, {
        credentials: "include",
        headers: {
            Accept: "application/x-ndjson",
        },
        signal: options.signal,
    });
    if (res.status === 401) {
        window.dispatchEvent(new CustomEvent("auth:unauthorized"));
        throw new Error("unauthorized");
    }
    if (!res.ok) {
        const text = await res.text();
        throw new Error(text.trim() || `HTTP ${res.status}`);
    }
    if (!res.body) {
        options.onDone?.({ type: "done", total: 0 });
        return;
    }

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";

    const dispatchEvent = (event) => {
        options.onEvent?.(event);
        if (event.type === "status") {
            options.onStatus?.(event);
        } else if (event.type === "section") {
            options.onSection?.(event.section, event);
        } else if (event.type === "error") {
            options.onError?.(event);
        } else if (event.type === "done") {
            options.onDone?.(event);
        }
    };

    const processLine = (line) => {
        const trimmed = line.trim();
        if (!trimmed) return;
        dispatchEvent(JSON.parse(trimmed));
    };

    while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let newlineIndex = buffer.indexOf("\n");
        while (newlineIndex >= 0) {
            processLine(buffer.slice(0, newlineIndex));
            buffer = buffer.slice(newlineIndex + 1);
            newlineIndex = buffer.indexOf("\n");
        }
    }

    buffer += decoder.decode();
    if (buffer.trim()) {
        processLine(buffer);
    }
}

export async function setNotePin(token, id, pinned) {
    return request(`/notes/${id}/pin`, {
        method: "POST",
        headers: authHeaders(token),
        body: JSON.stringify({ pinned }),
    });
}

// setNotePrivacy marks a note highly private: remote LLM providers never
// receive its content (archive chat excludes it, prompt-embedding call
// sites downgrade to the local LLM).
export async function setNotePrivacy(token, id, highPrivate) {
    return request(`/notes/${id}/privacy`, {
        method: "POST",
        headers: authHeaders(token),
        body: JSON.stringify({ high_private: highPrivate }),
    });
}

// fetchRelatedNotes returns the semantic neighbors of a note.
export async function fetchRelatedNotes(token, id) {
    return request(`/notes/${id}/related`, {
        headers: authHeaders(token),
    });
}

// streamArchiveChat asks a question over the archive (RAG). The server
// streams NDJSON events: status → sources → answer → done (or error).
export async function streamArchiveChat(token, query, options = {}) {
    const res = await fetch(`/notes/chat`, {
        method: "POST",
        credentials: "include",
        headers: {
            ...authHeaders(token),
            "Content-Type": "application/json",
            Accept: "application/x-ndjson",
        },
        body: JSON.stringify({ query }),
        signal: options.signal,
    });
    if (res.status === 401) {
        window.dispatchEvent(new CustomEvent("auth:unauthorized"));
        throw new Error("unauthorized");
    }
    if (!res.ok) {
        const text = await res.text();
        throw new Error(text.trim() || `HTTP ${res.status}`);
    }
    if (!res.body) {
        options.onDone?.({ type: "done" });
        return;
    }

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";

    const processLine = (line) => {
        const trimmed = line.trim();
        if (!trimmed) return;
        let event;
        try {
            event = JSON.parse(trimmed);
        } catch {
            return;
        }
        options.onEvent?.(event);
        if (event.type === "status") {
            options.onStatus?.(event);
        } else if (event.type === "sources") {
            options.onSources?.(event);
        } else if (event.type === "thinking.delta") {
            options.onThinkingDelta?.(event);
        } else if (event.type === "answer.delta") {
            options.onAnswerDelta?.(event);
        } else if (event.type === "answer") {
            options.onAnswer?.(event);
        } else if (event.type === "error") {
            options.onError?.(event);
        } else if (event.type === "done") {
            options.onDone?.(event);
        }
    };

    while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let newlineIndex = buffer.indexOf("\n");
        while (newlineIndex >= 0) {
            processLine(buffer.slice(0, newlineIndex));
            buffer = buffer.slice(newlineIndex + 1);
            newlineIndex = buffer.indexOf("\n");
        }
    }
    buffer += decoder.decode();
    if (buffer.trim()) {
        processLine(buffer);
    }
}

export async function fetchTags(token, query) {
    const q = query ? `?q=${encodeURIComponent(query)}` : "";
    return request(`/tags${q}`, { headers: authHeaders(token) });
}

export async function generateAutoTags(token, noteId) {
    return request(`/notes/${noteId}/auto-tags`, {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function pluginActionV2(token, noteId, actionID, params) {
    return request(`/notes/${noteId}/actions/${actionID}`, {
        method: "POST",
        headers: authHeaders(token),
        body: JSON.stringify({ params: params || null }),
    });
}

export async function fetchNoteTypes(token) {
    return request("/note-types", { headers: authHeaders(token) });
}

// --- File Attachments API ---

export async function deleteAttachment(token, noteId, fileId) {
    return request(`/notes/${noteId}/files/${fileId}`, {
        method: "DELETE",
        headers: authHeaders(token),
    });
}

// --- Chunked Upload API ---

export async function startChunkedUpload(token, noteId, inline, filename, mimeType, totalSize, chunkSize, totalChunks, fileSha256) {
    const params = new URLSearchParams();
    if (inline) params.set("inline", "1");
    params.set("filename", filename);
    params.set("mime_type", mimeType);
    params.set("total_size", String(totalSize));
    params.set("chunk_size", String(chunkSize));
    params.set("total_chunks", String(totalChunks));
    params.set("sha256", fileSha256);
    return request(`/notes/${noteId}/chunked/start?${params}`, { method: "POST" });
}

export async function uploadChunk(token, noteId, uploadId, chunkIndex, chunkBlob, sha256) {
    const formData = new FormData();
    formData.append("chunk", chunkBlob, "chunk");
    formData.append("index", String(chunkIndex));
    formData.append("sha256", sha256);
    return request(`/notes/${noteId}/chunked/${uploadId}/chunk`, {
        method: "POST",
        body: formData,
    });
}

// --- STT / Transcription API ---

export async function fetchSTTResult(token, fileId) {
    return request(`/files/${fileId}/stt`, {
        headers: authHeaders(token),
    });
}

export async function triggerSTT(token, fileId) {
    return request(`/files/${fileId}/stt`, {
        method: "POST",
        headers: authHeaders(token),
    });
}

// --- OCR API ---

export async function fetchOCRResult(token, fileId) {
    return request(`/files/${fileId}/ocr`, {
        headers: authHeaders(token),
    });
}

export async function triggerOCR(token, fileId) {
    return request(`/files/${fileId}/ocr`, {
        method: "POST",
        headers: authHeaders(token),
    });
}

// --- WebAuthn / Passkey API ---

function toBase64Url(buffer) {
    return btoa(String.fromCharCode(...new Uint8Array(buffer)))
        .replace(/=/g, "")
        .replace(/\+/g, "-")
        .replace(/\//g, "_");
}

function fromBase64Url(base64url) {
    base64url = base64url.replace(/-/g, "+").replace(/_/g, "/");
    while (base64url.length % 4) base64url += "=";
    return Uint8Array.from(atob(base64url), (c) => c.charCodeAt(0));
}

function prepareCreationOptions(publicKey) {
    return {
        publicKey: {
            ...publicKey,
            challenge: fromBase64Url(publicKey.challenge),
            user: {
                ...publicKey.user,
                id: fromBase64Url(publicKey.user.id),
            },
            excludeCredentials: publicKey.excludeCredentials?.map((c) => ({
                ...c,
                id: fromBase64Url(c.id),
            })),
        },
    };
}

function prepareRequestOptions(publicKey) {
    return {
        publicKey: {
            ...publicKey,
            challenge: fromBase64Url(publicKey.challenge),
            allowCredentials: publicKey.allowCredentials?.map((c) => ({
                ...c,
                id: fromBase64Url(c.id),
            })),
        },
    };
}

function encodeAttestationResponse(response) {
    return {
        id: response.id,
        rawId: toBase64Url(response.rawId),
        type: response.type,
        response: {
            clientDataJSON: toBase64Url(response.response.clientDataJSON),
            attestationObject: toBase64Url(response.response.attestationObject),
            transports: response.response.getTransports?.() || [],
        },
    };
}

function encodeAssertionResponse(response) {
    return {
        id: response.id,
        rawId: toBase64Url(response.rawId),
        type: response.type,
        response: {
            clientDataJSON: toBase64Url(response.response.clientDataJSON),
            authenticatorData: toBase64Url(response.response.authenticatorData),
            signature: toBase64Url(response.response.signature),
            userHandle: response.response.userHandle
                ? toBase64Url(response.response.userHandle)
                : null,
        },
    };
}

/**
 * Begin passkey registration. Requires an existing session cookie.
 */
export async function beginPasskeyRegistration(token) {
    const pubKeyOpts = await request("/webauthn/register/begin", {
        headers: authHeaders(token),
    });

    const prepared = prepareCreationOptions(pubKeyOpts);
    const credential = await navigator.credentials.create(prepared);

    const body = encodeAttestationResponse(credential);
    return request("/webauthn/register/finish", {
        method: "POST",
        headers: { ...authHeaders(token), "Content-Type": "application/json" },
        body: JSON.stringify(body),
    });
}

// --- Job Queue API ---

export async function fetchJobs(token) {
    return request("/jobs", { headers: authHeaders(token) });
}

export async function fetchJobStats(token) {
    return request("/jobs/stats", { headers: authHeaders(token) });
}

export async function retryJob(token, runId) {
    return request(`/jobs/${runId}/retry`, {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function cancelJob(token, runId) {
    return request(`/jobs/${runId}/cancel`, {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function triggerBackup(token) {
    return request("/backup/trigger", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function reindexNotes(token) {
    return request("/maintenance/reindex", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function reindexOCR(token) {
    return request("/maintenance/reindex-ocr", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function reindexAllOCR(token) {
    return request("/maintenance/reindex-ocr-all", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function reindexSTT(token) {
    return request("/maintenance/reindex-stt", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function reindexAllSTT(token) {
    return request("/maintenance/reindex-stt-all", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function refreshAllAutoTags(token) {
    return request("/maintenance/refresh-auto-tags", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function recalculateRecipeCategories(token) {
    return request("/maintenance/recalculate-recipe-categories", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function deleteUnknownS3Files(token) {
    return request("/maintenance/delete-unknown-s3-files", {
        method: "POST",
        headers: authHeaders(token),
    });
}

export async function deleteSearchLeftovers(token) {
    return request("/maintenance/delete-search-leftovers", {
        method: "POST",
        headers: authHeaders(token),
    });
}

/**
 * Begin passkey login (discoverable / usernameless).
 */
// --- System Status API ---

export async function fetchPrinterStatus(token) {
    return request("/system/printer-status", { headers: authHeaders(token) });
}

export async function fetchAIStatus(token) {
    return request("/system/ai-status", { headers: authHeaders(token) });
}

export async function fetchServerStats(token) {
    return request("/system/stats", { headers: authHeaders(token) });
}

export async function beginPasskeyLogin() {
    const pubKeyOpts = await request("/webauthn/login/begin");

    const prepared = prepareRequestOptions(pubKeyOpts);
    const credential = await navigator.credentials.get(prepared);

    const body = encodeAssertionResponse(credential);
    return request("/webauthn/login/finish", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
    });
}
