import { jest } from "@jest/globals";

// Tests for the live event bus (liveEvents.js), driving the real module
// through a fake `WebSocket` boundary. We deliberately do NOT define
// global.Worker, so ensureLiveWorker() returns null and startLiveUpdates
// falls back to the in-module socket path — the branch under test. The bus
// state (socket/timers/lastSeq/log/subscribers) lives at module scope, so
// each test gets a FRESH module via jest.resetModules() + lazy `require`.

// Fake WebSocket: captures instances, exposes send/close and the event slots
// the module assigns (onopen/onmessage/onclose/onerror).
class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
        this.url = url;
        this.readyState = FakeWebSocket.CONNECTING;
        this.send = jest.fn();
        this.close = jest.fn(() => {
            this.readyState = FakeWebSocket.CLOSED;
        });
        this.onopen = null;
        this.onmessage = null;
        this.onclose = null;
        this.onerror = null;
        FakeWebSocket.instances.push(this);
    }
}
FakeWebSocket.instances = [];

global.WebSocket = FakeWebSocket;

// window provides location (for buildLiveURL). The device announce on
// connect is mocked out below (hermetic — no localStorage/WebCrypto).
global.window = {
    location: { protocol: "http:", host: "localhost:8080" },
};

jest.mock("../device/store.js", () => ({
    getOrCreateDevice: jest.fn().mockResolvedValue({ id: "test-device" }),
}));

function freshBus() {
    jest.resetModules();
    return require("../liveEvents.js");
}

function connect(bus) {
    bus.startLiveUpdates();
    const socket = FakeWebSocket.instances[FakeWebSocket.instances.length - 1];
    socket.readyState = FakeWebSocket.OPEN;
    socket.onopen();
    return socket;
}

// Deliver one server frame through the socket.
function serverFrame(socket, payload) {
    socket.onmessage({ data: JSON.stringify(payload) });
}

beforeEach(() => {
    jest.useFakeTimers({ doNotFake: ["performance", "Date"] });
    FakeWebSocket.instances.length = 0;
});
afterEach(() => {
    jest.useRealTimers();
});

describe("live event bus connection", () => {
    test("startLiveUpdates opens a WebSocket at the /ws URL and signals connecting", () => {
        const bus = freshBus();
        bus.startLiveUpdates();

        expect(FakeWebSocket.instances).toHaveLength(1);
        expect(FakeWebSocket.instances[0].url).toBe("ws://localhost:8080/ws");
        expect(bus.liveConnecting.value).toBe(true);
        expect(bus.liveConnected.value).toBe(false);
    });

    test("builds the wss URL for an https origin", () => {
        global.window.location.protocol = "https:";
        global.window.location.host = "example.com";
        const bus = freshBus();
        bus.startLiveUpdates();
        expect(FakeWebSocket.instances[0].url).toBe("wss://example.com/ws");
        global.window.location.protocol = "http:";
        global.window.location.host = "localhost:8080";
    });

    test("onopen sets connected and starts pings", () => {
        const bus = freshBus();
        const socket = connect(bus);

        expect(bus.liveConnected.value).toBe(true);
        expect(bus.liveConnecting.value).toBe(false);

        jest.advanceTimersByTime(1000);
        expect(socket.send).toHaveBeenCalled();
        const ping = JSON.parse(socket.send.mock.calls[0][0]);
        expect(ping.type).toBe("ping");
        expect(typeof ping.client_sent_at_ms).toBe("number");
    });

    test("pong updates the latency refs", () => {
        const bus = freshBus();
        const socket = connect(bus);
        jest.advanceTimersByTime(1000);
        const clientSentAtMs = JSON.parse(socket.send.mock.calls[0][0])
            .client_sent_at_ms;

        serverFrame(socket, {
            type: "pong",
            client_sent_at_ms: clientSentAtMs,
            server_received_at_us: 1000,
            server_sent_at_us: 2500,
        });

        expect(typeof bus.liveLatency.value).toBe("number");
        expect(bus.liveLatencyDetail.value.clientSentAtMs).toBe(clientSentAtMs);
        expect(bus.liveLatencyDetail.value.serverReceivedAtUs).toBe(1000);
        expect(bus.liveLatencyDetail.value.serverSentAtUs).toBe(2500);
    });

    test("disconnect clears latency and schedules a bounded reconnect", () => {
        const bus = freshBus();
        const socket = connect(bus);
        serverFrame(socket, {
            type: "pong",
            client_sent_at_ms: 1,
            server_sent_at_us: 2,
        });
        expect(bus.liveLatency.value).not.toBeNull();

        socket.onclose();
        expect(bus.liveConnected.value).toBe(false);
        expect(bus.liveLatency.value).toBeNull();
        expect(bus.liveLatencyDetail.value).toBeNull();

        jest.advanceTimersByTime(1000);
        expect(FakeWebSocket.instances).toHaveLength(2);
    });

    test("stopLiveUpdates closes the socket and cancels the reconnect", () => {
        const bus = freshBus();
        const socket = connect(bus);
        bus.stopLiveUpdates();

        expect(socket.close).toHaveBeenCalled();
        expect(bus.liveConnected.value).toBe(false);
        jest.advanceTimersByTime(20000);
        expect(FakeWebSocket.instances).toHaveLength(1);
    });
});

describe("live event bus fan-out", () => {
    test("typed subscriptions receive only their event type", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const notes = jest.fn();
        const jobs = jest.fn();
        bus.onNotesChanged(notes);
        bus.onJobChanged(jobs);

        serverFrame(socket, { type: "notes.changed", reason: "updated", note_ids: [5] });
        serverFrame(socket, { type: "jobs.changed", job: { run_id: 9, status: "done" } });

        expect(notes).toHaveBeenCalledTimes(1);
        expect(notes).toHaveBeenCalledWith(
            expect.objectContaining({ type: "notes.changed", note_ids: [5] }),
        );
        expect(jobs).toHaveBeenCalledTimes(1);
        expect(jobs).toHaveBeenCalledWith(
            expect.objectContaining({
                job: { run_id: 9, status: "done" },
            }),
        );
    });

    test("onPluginProgress filters by plugin id and unwraps the payload", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const handler = jest.fn();
        bus.onPluginProgress("rss", handler);

        serverFrame(socket, {
            type: "plugin.progress",
            plugin_progress: { plugin_id: "other", data: "x" },
        });
        serverFrame(socket, {
            type: "plugin.progress",
            plugin_progress: { plugin_id: "rss", data: "y" },
        });

        expect(handler).toHaveBeenCalledTimes(1);
        expect(handler).toHaveBeenCalledWith({ plugin_id: "rss", data: "y" });
    });

    test("onDevicePresence covers online and offline frames", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const handler = jest.fn();
        bus.onDevicePresence(handler);

        serverFrame(socket, { type: "device.online", device_id: "a" });
        serverFrame(socket, { type: "device.offline", device_id: "a" });

        expect(handler).toHaveBeenCalledTimes(2);
    });

    test("ephemeral frames (no seq) are forwarded but not logged for replay", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const seen = [];
        bus.onEditSync((msg) => seen.push(msg));

        serverFrame(socket, { type: "edit.sync", note_id: 3, editing: true });
        expect(seen).toHaveLength(1);
        expect(bus.liveSeq()).toBe(0);
    });

    test("one failing handler does not break the others", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const consoleError = jest
            .spyOn(console, "error")
            .mockImplementation(() => {});
        const good = jest.fn();
        bus.onNotesChanged(() => {
            throw new Error("boom");
        });
        bus.onNotesChanged(good);

        serverFrame(socket, { type: "notes.changed", note_ids: [1] });

        expect(good).toHaveBeenCalledTimes(1);
        consoleError.mockRestore();
    });

    test("unsubscribe stops delivery", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const handler = jest.fn();
        const off = bus.onNotesChanged(handler);
        serverFrame(socket, { type: "notes.changed", note_ids: [1] });
        off();
        serverFrame(socket, { type: "notes.changed", note_ids: [2] });
        expect(handler).toHaveBeenCalledTimes(1);
    });
});

describe("live event bus reliability (seq + replay)", () => {
    test("seq-carrying events advance liveSeq and are deduped", () => {
        const bus = freshBus();
        const socket = connect(bus);
        const handler = jest.fn();
        bus.onNotesChanged(handler);

        serverFrame(socket, { type: "notes.changed", seq: 1, note_ids: [1] });
        serverFrame(socket, { type: "notes.changed", seq: 1, note_ids: [1] }); // replayed overlap
        serverFrame(socket, { type: "notes.changed", seq: 2, note_ids: [2] });

        expect(handler).toHaveBeenCalledTimes(2);
        expect(bus.liveSeq()).toBe(2);
    });

    test("subscribeEvents with sinceSeq replays logged events to the late subscriber", () => {
        const bus = freshBus();
        const socket = connect(bus);

        serverFrame(socket, { type: "jobs.changed", seq: 1, job: { run_id: 1 } });
        serverFrame(socket, { type: "jobs.changed", seq: 2, job: { run_id: 2 } });
        serverFrame(socket, { type: "notes.changed", seq: 3, note_ids: [7] });

        // The action was triggered at seq 1: only the missed events replay.
        const handler = jest.fn();
        bus.subscribeEvents(["jobs.changed"], handler, { sinceSeq: 1 });

        expect(handler).toHaveBeenCalledTimes(1);
        expect(handler).toHaveBeenCalledWith(
            expect.objectContaining({ job: { run_id: 2 } }),
        );

        // Live delivery continues after the replay.
        serverFrame(socket, { type: "jobs.changed", seq: 4, job: { run_id: 4 } });
        expect(handler).toHaveBeenCalledTimes(2);
    });

    test("fresh ready reports synced=false; in-sync reconnect sends nothing", () => {
        const bus = freshBus();
        let socket = connect(bus);
        const readyHandler = jest.fn();
        bus.onLiveReady(readyHandler);

        serverFrame(socket, { type: "live.ready", seq: 0 });
        expect(readyHandler).toHaveBeenCalledWith(
            expect.objectContaining({ synced: false, seq: 0 }),
        );
        readyHandler.mockClear();

        // Events 1-2 arrive, then the connection drops and reconnects.
        serverFrame(socket, { type: "notes.changed", seq: 1, note_ids: [1] });
        serverFrame(socket, { type: "notes.changed", seq: 2, note_ids: [2] });
        socket.onclose();
        jest.advanceTimersByTime(1000);
        socket = connect(bus);

        // Reconnect with the server exactly at our last seq: in sync, no
        // replay request, ready is still reported (consumers decide).
        serverFrame(socket, { type: "live.ready", seq: 2 });
        const requests = socket.send.mock.calls
            .map((c) => JSON.parse(c[0]))
            .filter((m) => m.type === "replay_request");
        expect(requests).toHaveLength(0);
        expect(readyHandler).toHaveBeenCalledWith(
            expect.objectContaining({ synced: true, seq: 2 }),
        );
    });

    test("reconnect with a seq gap sends replay_request and replays exactly once", () => {
        const bus = freshBus();
        let socket = connect(bus);

        serverFrame(socket, { type: "notes.changed", seq: 1, note_ids: [1] });
        socket.onclose();

        // Events 2-3 happen while disconnected.
        jest.advanceTimersByTime(1000);
        socket = connect(bus);
        serverFrame(socket, { type: "live.ready", seq: 3 });

        const requests = socket.send.mock.calls
            .map((c) => JSON.parse(c[0]))
            .filter((m) => m.type === "replay_request");
        expect(requests).toEqual([{ type: "replay_request", last_seq: 1 }]);

        // The server replays 2 and 3; the bus processes each exactly once.
        const handler = jest.fn();
        bus.onNotesChanged(handler);
        serverFrame(socket, { type: "notes.changed", seq: 2, note_ids: [2] });
        serverFrame(socket, { type: "notes.changed", seq: 3, note_ids: [3] });
        serverFrame(socket, { type: "notes.changed", seq: 3, note_ids: [3] }); // overlap

        expect(handler).toHaveBeenCalledTimes(2);
        expect(bus.liveSeq()).toBe(3);
    });

    test("live.resync reports an unsynced ready and resumes from the carried seq", () => {
        const bus = freshBus();
        const socket = connect(bus);
        serverFrame(socket, { type: "notes.changed", seq: 5, note_ids: [1] });

        const readyHandler = jest.fn();
        bus.onLiveReady(readyHandler);
        serverFrame(socket, { type: "live.resync", seq: 9 });

        expect(readyHandler).toHaveBeenCalledWith(
            expect.objectContaining({ synced: false, seq: 9 }),
        );

        // The connection resumes from seq 9: a reconnect at the same seq is
        // in sync (no replay request).
        socket.onclose();
        jest.advanceTimersByTime(1000);
        const socket2 = connect(bus);
        serverFrame(socket2, { type: "live.ready", seq: 9 });
        const requests = socket2.send.mock.calls
            .map((c) => JSON.parse(c[0]))
            .filter((m) => m.type === "replay_request");
        expect(requests).toHaveLength(0);
    });

    test("the bus log is bounded: ancient events are evicted", () => {
        const bus = freshBus();
        const socket = connect(bus);
        for (let i = 1; i <= 600; i++) {
            serverFrame(socket, { type: "notes.changed", seq: i, note_ids: [i] });
        }

        // A late subscriber from seq 0 replays at most the 512 newest.
        const handler = jest.fn();
        bus.subscribeEvents(["notes.changed"], handler, { sinceSeq: 0 });
        expect(handler).toHaveBeenCalledTimes(512);
        expect(handler.mock.calls[0][0].seq).toBe(89);
    });
});
