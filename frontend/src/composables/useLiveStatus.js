import { liveConnected, liveLatency, liveLatencyDetail } from "../liveEvents.js";

// Thin compatibility shim: the live status refs now come straight from the
// live event bus (liveEvents.js owns the connection), so every view shares
// one reactive truth — no window events, no listener bookkeeping. The
// historical ws* names are kept: templates bind them directly.
export function useLiveStatus() {
    return {
        wsConnected: liveConnected,
        wsLatency: liveLatency,
        wsLatencyDetail: liveLatencyDetail,
    };
}
