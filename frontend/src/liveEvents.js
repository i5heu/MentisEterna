// LiveEvents — the app's single typed live-event bus.
//
// The whole page keeps ONE long-lived connection (a websocket owned by
// live.worker.js, with an in-module fallback when Worker is unavailable).
// Every server-side change arrives here as a typed message
// (notes.changed, jobs.changed, jobs.progress, plugin.progress, edit.*,
// device.*) and is fanned out only to the components that subscribed for
// exactly that type — no component parses the raw stream, and nothing polls.
//
// Reliability contract (the piece that lets all legacy refresh/poll code
// go away):
//
//   - State-change events carry a monotonic `seq`. The connection layer
//     (worker/fallback) tracks the last seen seq and, on reconnect, asks
//     the server to replay exactly the missed events (replay_request); a
//     live.resync answer surfaces as a non-synced ready and the consumers
//     refetch everything — the same recovery a fresh page load performs.
//   - The bus keeps a bounded log of recent events. A subscriber created
//     AFTER an event landed can pass `sinceSeq` (captured via liveSeq()
//     before triggering an action) and get the missed events replayed to
//     it — the "job finished before the action POST resolved" race class
//     is structurally closed.

import { ref } from "vue";
import { getOrCreateDevice } from "./device/store.js";
import { signDeviceHello } from "./device/crypto.js";

// ---------------------------------------------------------------------------
// Device hello proof-of-possession (M-5/M-6)
// ---------------------------------------------------------------------------

// The server sends a per-connection nonce in live.ready. The device.hello
// must be sent AFTER the nonce arrives (not on socket connect) so it can
// carry a valid proof-of-possession signature.
let currentHelloNonce = "";

/**
 * Send device.hello with proof-of-possession (M-5/M-6). Signs the server's
 * per-connection nonce with this device's ECDSA private key and includes the
 * public key JWK + signature. The server verifies that the public key's
 * SHA-256 fingerprint matches the claimed device id and that the signature
 * is valid — preventing any session holder from claiming another device's id.
 */
export async function sendDeviceHello() {
    if (!currentHelloNonce) return; // nonce not yet received; will retry on live.ready
    try {
        const me = await getOrCreateDevice();
        const pop = await signDeviceHello(
            me.privateKeyEcdsa,
            me.publicKeyJwk,
            me.id,
            currentHelloNonce,
        );
        sendLiveMessage({
            type: "device.hello",
            device_id: me.id,
            public_key_jwk: pop.publicKeyJwk,
            signature: pop.signature,
        });
    } catch {
        // Best-effort: presence/queue-drain will retry on next connect.
    }
}

// ---------------------------------------------------------------------------
// Connection status (module-level refs so every view shares one truth)
// ---------------------------------------------------------------------------

export const liveConnected = ref(false);
export const liveConnecting = ref(false);
export const liveLatency = ref(null);
export const liveLatencyDetail = ref(null);

// ---------------------------------------------------------------------------
// Bus state
// ---------------------------------------------------------------------------

// Bounded log of recent state-change events for late-subscriber replay.
// Entries: {seq, type, payload}. seq 0 entries (ephemeral frames) are not
// logged — replay only covers state changes.
const LOG_MAX_EVENTS = 512;
const LOG_MAX_BYTES = 2 * 1024 * 1024;
const eventLog = [];
let logBytes = 0;
let lastSeq = 0;

// type -> Set(handler)
const subscribers = new Map();

/** The highest event seq this page has observed (0 before any event). */
export function liveSeq() {
    return lastSeq;
}

function appendLog(type, payload, seq) {
    let size = 0;
    try {
        size = JSON.stringify(payload).length;
    } catch {
        // Unserializable payload (cyclic): log it with a nominal size of 0.
    }
    eventLog.push({ seq, type, payload, size });
    logBytes += size;
    while (
        eventLog.length > LOG_MAX_EVENTS ||
        (logBytes > LOG_MAX_BYTES && eventLog.length > 1)
    ) {
        logBytes -= eventLog[0].size;
        eventLog.shift();
    }
}

function callHandler(handler, payload) {
    try {
        handler(payload);
    } catch (err) {
        console.error("live event handler failed", err);
    }
}

function emit(type, payload) {
    const set = subscribers.get(type);
    if (!set) return;
    for (const handler of [...set]) {
        callHandler(handler, payload);
    }
}

function subscribeType(type, handler) {
    let set = subscribers.get(type);
    if (!set) {
        set = new Set();
        subscribers.set(type, set);
    }
    set.add(handler);
    return () => {
        const s = subscribers.get(type);
        if (!s) return;
        s.delete(handler);
        if (s.size === 0) {
            subscribers.delete(type);
        }
    };
}

/**
 * Subscribe to one or more event types. With `opts.sinceSeq` (a number,
 * typically captured via liveSeq() right before triggering an action) the
 * matching events already in the bus log are replayed to the handler first,
 * in seq order — a late subscriber can never miss an event that already
 * happened. Returns an unsubscribe function.
 */
export function subscribeEvents(types, handler, opts = {}) {
    const list = Array.isArray(types) ? types : [types];
    if (typeof opts.sinceSeq === "number") {
        for (const entry of eventLog) {
            if (entry.seq > opts.sinceSeq && list.includes(entry.type)) {
                callHandler(handler, entry.payload);
            }
        }
    }
    const offs = list.map((type) => subscribeType(type, handler));
    return () => offs.forEach((off) => off());
}

/** Live-only subscription to one event type (no log replay). */
export function onLiveEvent(type, handler) {
    return subscribeType(type, handler);
}

// ---------------------------------------------------------------------------
// Typed subscriptions — the filtering vocabulary the rest of the app uses
// ---------------------------------------------------------------------------

/** notes.changed: {reason, note_ids, upload_resolution?, seq}. */
export function onNotesChanged(handler, opts) {
    return subscribeEvents("notes.changed", handler, opts);
}

/** jobs.changed: a run lifecycle event {job: RunEvent, seq}. */
export function onJobChanged(handler, opts) {
    return subscribeEvents("jobs.changed", handler, opts);
}

/** jobs.progress: a run progress event {job: RunEvent, seq}. */
export function onJobProgress(handler, opts) {
    return subscribeEvents("jobs.progress", handler, opts);
}

/** plugin.progress, filtered to one plugin: handler({plugin_id, data}). */
export function onPluginProgress(pluginID, handler) {
    return subscribeEvents("plugin.progress", (msg) => {
        const pp = msg.plugin_progress;
        if (!pp || pp.plugin_id !== pluginID) return;
        handler(pp);
    });
}

/** device.msg relayed from a paired peer: the teleport/pairing channel. */
export function onDeviceMsg(handler) {
    return subscribeType("device.msg", handler);
}

/** device.status: the relay's per-message outcome for our own sends. */
export function onDeviceStatus(handler) {
    return subscribeType("device.status", handler);
}

/** device.online / device.offline presence frames: handler(payload). */
export function onDevicePresence(handler) {
    const offOn = subscribeType("device.online", handler);
    const offOff = subscribeType("device.offline", handler);
    return () => {
        offOn();
        offOff();
    };
}

/** edit.sync presence from another editing device of the same user. */
export function onEditSync(handler) {
    return subscribeType("edit.sync", handler);
}

/** edit.body live-typing from another editing device of the same user. */
export function onEditBody(handler) {
    return subscribeType("edit.body", handler);
}

/**
 * live.ready: the connection (re)established. {seq, synced} — synced true
 * means the page kept its state (exact match or the gap is being replayed
 * right now); synced false means "refetch everything" (fresh page or a
 * resync after an unrepresentable gap).
 */
export function onLiveReady(handler) {
    return subscribeType("live.ready", handler);
}

// ---------------------------------------------------------------------------
// Inbound processing
// ---------------------------------------------------------------------------

function processInbound(payload) {
    if (!payload || !payload.type) return;
    const seq = typeof payload.seq === "number" ? payload.seq : 0;
    if (seq > 0) {
        if (seq <= lastSeq) {
            return; // replayed overlap: already handled exactly once
        }
        lastSeq = seq;
        appendLog(payload.type, payload, seq);
    }
    emit(payload.type, payload);
}

function processReady(detail) {
    const seq = typeof detail?.seq === "number" ? detail.seq : 0;
    // M-5/M-6: store the PoP nonce and send device.hello with a valid
    // signature. The hello must wait for live.ready (which carries the
    // nonce) — sending it on socket connect would lack the challenge.
    if (typeof detail?.nonce === "string" && detail.nonce) {
        currentHelloNonce = detail.nonce;
        sendDeviceHello();
    }
    emit("live.ready", { type: "live.ready", seq, synced: !!detail?.synced });
}

function setStatus(connected, connecting) {
    liveConnected.value = connected;
    liveConnecting.value = connecting;
    if (!connected) {
        liveLatency.value = null;
        liveLatencyDetail.value = null;
        currentHelloNonce = ""; // nonce is per-connection; clear on disconnect
    }
}

function setLatency(detail) {
    liveLatency.value = detail?.ms ?? null;
    liveLatencyDetail.value = detail ?? null;
}

// ---------------------------------------------------------------------------
// Connection layer — worker-backed websocket with an in-module fallback
// ---------------------------------------------------------------------------

let liveWorker = null;
let liveSocket = null;
let liveReconnectTimer = null;
let liveReconnectAttempt = 0;
let liveConnectionDesired = false;
let livePingTimer = null;
let livePingSentAt = null;

function buildLiveURL() {
    const scheme = window.location.protocol === "https:" ? "wss" : "ws";
    return `${scheme}://${window.location.host}/ws`;
}

function roundLatency(ms) {
    return Math.round(ms * 10) / 10;
}

function buildLatencyDetail(payload, fallbackClientSentAt) {
    const clientSentAt =
        typeof payload.client_sent_at_ms === "number"
            ? payload.client_sent_at_ms
            : fallbackClientSentAt;
    if (typeof clientSentAt !== "number") {
        return null;
    }

    const detail = {
        ms: roundLatency(performance.now() - clientSentAt),
        clientSentAtMs: clientSentAt,
    };

    if (
        typeof payload.server_received_at_us === "number" &&
        typeof payload.server_sent_at_us === "number" &&
        payload.server_sent_at_us >= payload.server_received_at_us
    ) {
        detail.serverReceivedAtUs = payload.server_received_at_us;
        detail.serverSentAtUs = payload.server_sent_at_us;
        detail.serverProcessingMs = roundLatency(
            (payload.server_sent_at_us - payload.server_received_at_us) / 1000,
        );
    }

    return detail;
}

function handleWorkerMessage(event) {
    const data = event.data || {};
    if (data.type === "status") {
        setStatus(!!data.detail?.connected, !!data.detail?.connecting);
        return;
    }
    if (data.type === "latency") {
        setLatency(data.detail || null);
        return;
    }
    if (data.type === "ready") {
        processReady(data.detail || {});
        return;
    }
    if (data.type === "message") {
        processInbound(data.detail);
    }
}

function ensureLiveWorker() {
    if (typeof window === "undefined" || typeof Worker === "undefined") {
        return null;
    }
    if (liveWorker) {
        return liveWorker;
    }
    try {
        liveWorker = new Worker(new URL("./live.worker.js", import.meta.url), {
            type: "module",
        });
        liveWorker.onmessage = handleWorkerMessage;
        liveWorker.onerror = (error) => {
            console.error("live worker failed", error);
        };
    } catch (error) {
        console.error("live worker unavailable", error);
        liveWorker = null;
    }
    return liveWorker;
}

function scheduleLiveReconnect() {
    if (!liveConnectionDesired || liveReconnectTimer) return;
    const delay = Math.min(1000 * 2 ** liveReconnectAttempt, 10000);
    liveReconnectAttempt += 1;
    liveReconnectTimer = setTimeout(() => {
        liveReconnectTimer = null;
        openLiveSocket();
    }, delay);
}

// Fallback path state (mirrors the worker's seq/replay protocol).
let fallbackLastSeq = 0;

function openLiveSocket() {
    if (typeof window === "undefined" || typeof WebSocket === "undefined") {
        return;
    }
    if (
        liveSocket &&
        (liveSocket.readyState === WebSocket.OPEN ||
            liveSocket.readyState === WebSocket.CONNECTING)
    ) {
        return;
    }

    const socket = new WebSocket(buildLiveURL());
    liveSocket = socket;
    setStatus(false, true);

    socket.onopen = () => {
        if (liveSocket !== socket) {
            socket.close();
            return;
        }
        liveReconnectAttempt = 0;
        setStatus(true, false);
        startLivePings(socket);
    };

    socket.onmessage = (event) => {
        let payload;
        try {
            payload = JSON.parse(event.data);
        } catch (error) {
            console.error("live message parse failed", error);
            return;
        }
        if (payload.type === "pong") {
            const detail = buildLatencyDetail(payload, livePingSentAt);
            livePingSentAt = null;
            if (detail) {
                setLatency(detail);
            }
            return;
        }
        if (payload.type === "live.ready") {
            const seq = typeof payload.seq === "number" ? payload.seq : 0;
            const synced = fallbackLastSeq > 0;
            if (synced && seq !== fallbackLastSeq) {
                socket.send(
                    JSON.stringify({
                        type: "replay_request",
                        last_seq: fallbackLastSeq,
                    }),
                );
            }
            // M-5/M-6: forward the device.hello PoP nonce.
            const nonce = typeof payload.nonce === "string" ? payload.nonce : "";
            processReady({ seq, synced, nonce });
            return;
        }
        if (payload.type === "live.resync") {
            fallbackLastSeq =
                typeof payload.seq === "number" ? payload.seq : 0;
            processReady({ seq: fallbackLastSeq, synced: false });
            return;
        }
        if (typeof payload.seq === "number" && payload.seq > 0) {
            if (fallbackLastSeq > 0 && payload.seq <= fallbackLastSeq) {
                return; // replayed overlap
            }
            fallbackLastSeq = payload.seq;
        }
        processInbound(payload);
    };

    socket.onerror = () => {
        socket.close();
    };

    socket.onclose = () => {
        if (liveSocket === socket) {
            liveSocket = null;
        }
        stopLivePings();
        setStatus(false, false);
        scheduleLiveReconnect();
    };
}

function startLivePings(socket) {
    stopLivePings();
    livePingTimer = setInterval(() => {
        if (socket.readyState === WebSocket.OPEN && livePingSentAt === null) {
            livePingSentAt = performance.now();
            socket.send(
                JSON.stringify({
                    type: "ping",
                    client_sent_at_ms: livePingSentAt,
                }),
            );
        }
    }, 1000);
}

function stopLivePings() {
    livePingSentAt = null;
    if (livePingTimer) {
        clearInterval(livePingTimer);
        livePingTimer = null;
    }
}

/** Start the live event stream (idempotent). */
export function startLiveUpdates() {
    liveConnectionDesired = true;
    const worker = ensureLiveWorker();
    if (worker) {
        worker.postMessage({ type: "start", url: buildLiveURL() });
        return;
    }
    openLiveSocket();
}

/** Stop the live event stream and drop all connection state. */
export function stopLiveUpdates() {
    liveConnectionDesired = false;
    liveReconnectAttempt = 0;
    if (liveWorker) {
        liveWorker.terminate();
        liveWorker = null;
    }
    stopLivePings();
    if (liveReconnectTimer) {
        clearTimeout(liveReconnectTimer);
        liveReconnectTimer = null;
    }
    if (liveSocket) {
        const socket = liveSocket;
        liveSocket = null;
        socket.onopen = null;
        socket.onmessage = null;
        socket.onerror = null;
        socket.onclose = null;
        if (
            socket.readyState === WebSocket.OPEN ||
            socket.readyState === WebSocket.CONNECTING
        ) {
            socket.close();
        }
    }
    fallbackLastSeq = 0;
    setStatus(false, false);
}

/**
 * Send one frame to the server over the live connection (edit.sync,
 * edit.body, device.hello, device.msg, device.ack, …). Fire-and-forget —
 * replies arrive as subscribed events.
 */
export function sendLiveMessage(payload) {
    if (liveWorker) {
        liveWorker.postMessage({ type: "send", payload });
        return;
    }
    if (liveSocket && liveSocket.readyState === WebSocket.OPEN) {
        liveSocket.send(JSON.stringify(payload));
    }
}
