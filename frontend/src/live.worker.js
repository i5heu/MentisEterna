// Live event stream worker: owns the long-lived websocket connection so it
// survives SPA view switches, and tracks the last seen event sequence number
// (seq) across reconnects. On every (re)connect the server's live.ready
// frame carries its current seq:
//
//   - fresh page (no state): the worker reports ready to the page, which
//     refetches everything;
//   - reconnect with seq == lastSeq: in sync — nothing was missed;
//   - reconnect with seq != lastSeq: the worker sends replay_request with
//     its last seen seq and the server replays exactly the missed events
//     (a live.resync answer means the gap was too old — the page refetches
//     everything and resumes from the carried seq).
//
// Only state-change events (notes.changed, jobs.*, plugin.progress) carry
// seq; ephemeral frames (edit presence, device traffic, pong) do not and
// pass straight through.

let liveSocket = null;
let liveReconnectTimer = null;
let liveReconnectAttempt = 0;
let liveConnectionDesired = false;
let livePingTimer = null;
let livePingSentAt = null;
let liveURL = "";
let lastSeq = 0;

function post(type, detail) {
    self.postMessage({ type, detail });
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

function scheduleLiveReconnect() {
    if (!liveConnectionDesired || liveReconnectTimer) return;
    const delay = Math.min(1000 * 2 ** liveReconnectAttempt, 10000);
    liveReconnectAttempt += 1;
    liveReconnectTimer = self.setTimeout(() => {
        liveReconnectTimer = null;
        openLiveSocket();
    }, delay);
}

function openLiveSocket() {
    if (typeof WebSocket === "undefined" || !liveURL) {
        return;
    }
    if (
        liveSocket &&
        (liveSocket.readyState === WebSocket.OPEN ||
            liveSocket.readyState === WebSocket.CONNECTING)
    ) {
        return;
    }

    const socket = new WebSocket(liveURL);
    liveSocket = socket;
    post("status", { connected: false, connecting: true });

    socket.onopen = () => {
        if (liveSocket !== socket) {
            socket.close();
            return;
        }
        liveReconnectAttempt = 0;
        post("status", { connected: true, connecting: false });
        startLivePings(socket);
    };

    socket.onmessage = (event) => {
        let payload;
        try {
            payload = JSON.parse(event.data);
        } catch (error) {
            console.error("live worker message parse failed", error);
            return;
        }
        if (payload.type === "pong") {
            const detail = buildLatencyDetail(payload, livePingSentAt);
            livePingSentAt = null;
            if (detail) {
                post("latency", detail);
            }
            return;
        }
        if (payload.type === "live.ready") {
            const seq = typeof payload.seq === "number" ? payload.seq : 0;
            // A client that has seen events before keeps its page state:
            // either it is exactly in sync or the gap is being replayed
            // right now. A fresh page (lastSeq 0) refetches everything.
            const synced = lastSeq > 0;
            if (synced && seq !== lastSeq) {
                socket.send(
                    JSON.stringify({
                        type: "replay_request",
                        last_seq: lastSeq,
                    }),
                );
            }
            // M-5/M-6: forward the device.hello PoP nonce to the page.
            const nonce = typeof payload.nonce === "string" ? payload.nonce : "";
            post("ready", { seq, synced, nonce });
            return;
        }
        if (payload.type === "live.resync") {
            // The gap could not be replayed: the page refetches everything
            // and resumes from the seq the server reported.
            lastSeq = typeof payload.seq === "number" ? payload.seq : 0;
            post("ready", { seq: lastSeq, synced: false });
            return;
        }
        if (typeof payload.seq === "number" && payload.seq > 0) {
            // Replayed overlaps and racing live frames are dropped by the
            // seq check — every state-change event is handled exactly once.
            if (lastSeq > 0 && payload.seq <= lastSeq) {
                return;
            }
            lastSeq = payload.seq;
        }
        post("message", payload);
    };

    socket.onerror = () => {
        socket.close();
    };

    socket.onclose = () => {
        if (liveSocket === socket) {
            liveSocket = null;
        }
        stopLivePings();
        post("status", { connected: false, connecting: false });
        scheduleLiveReconnect();
    };
}

function startLivePings(socket) {
    stopLivePings();
    livePingTimer = self.setInterval(() => {
        if (
            socket.readyState === WebSocket.OPEN &&
            livePingSentAt === null
        ) {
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
        self.clearInterval(livePingTimer);
        livePingTimer = null;
    }
}

function stopLiveSocket() {
    liveConnectionDesired = false;
    liveReconnectAttempt = 0;
    lastSeq = 0;
    stopLivePings();
    if (liveReconnectTimer) {
        self.clearTimeout(liveReconnectTimer);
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
    post("status", { connected: false, connecting: false });
}

self.addEventListener("message", (event) => {
    const data = event.data || {};
    if (data.type === "start") {
        liveURL = data.url || "";
        liveConnectionDesired = true;
        openLiveSocket();
        return;
    }
    if (data.type === "stop") {
        stopLiveSocket();
        return;
    }
    if (data.type === "send") {
        if (liveSocket && liveSocket.readyState === WebSocket.OPEN) {
            liveSocket.send(JSON.stringify(data.payload));
        }
    }
});
