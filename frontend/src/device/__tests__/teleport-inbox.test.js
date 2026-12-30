// Teleport incoming inbox (M-9): completed transfers must survive the teleport
// modal being closed at assembly time.
//
// node jest env: localStorage shimmed in-memory, IndexedDB from a fresh
// fake-indexeddb IDBFactory per test, liveEvents mocked (captures outbound
// envelopes). teleport.js/store.js keep module-level state (transfers,
// inbox, device cache), so each test gets fresh modules via
// jest.resetModules() + lazy require within one reset window.

import { jest } from "@jest/globals";
import { IDBFactory } from "fake-indexeddb";

const storage = new Map();
global.localStorage = {
    getItem: (k) => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
    clear: () => storage.clear(),
};

jest.mock("../../liveEvents.js", () => ({
    sendLiveMessage: jest.fn(),
    sendDeviceHello: jest.fn(),
    onDeviceMsg: jest.fn(() => () => {}),
    onDeviceStatus: jest.fn(() => () => {}),
}));

function freshModules() {
    jest.resetModules();
    return {
        crypto: require("../crypto.js"),
        store: require("../store.js"),
        teleport: require("../teleport.js"),
        liveEvents: require("../../liveEvents.js"),
    };
}

async function pairedRemote(mods) {
    const remote = await mods.crypto.generateDeviceKeyPair();
    const peer = await mods.store.addPeer("Remote Dev", remote.publicKeyJwk);
    return { remote, peer };
}

// Deliver a queued inbound teleport chunk, encrypted with the shared
// session key from the remote peer's side, as the server would relay it.
async function deliverInboundChunk(mods, remote, frame, queueId) {
    const me = await mods.store.getOrCreateDevice();
    const key = await mods.crypto.deriveSessionKey(remote.privateKeyJwk, me.publicKeyJwk);
    const data = await mods.crypto.encryptJSON(key, frame);
    return mods.teleport.handleDeviceMsg({
        type: "device.msg",
        from_device_id: await mods.crypto.fingerprint(remote.publicKeyJwk),
        channel: "teleport",
        queue_id: queueId,
        data,
    });
}

function acks(mods) {
    return mods.liveEvents.sendLiveMessage.mock.calls
        .map(([payload]) => payload)
        .filter((m) => m.type === "device.ack");
}

function textFrame(transferId, text, extra = {}) {
    return {
        op: "chunk",
        transfer_id: transferId,
        kind: "text",
        name: "",
        mime: "text/plain",
        size: new TextEncoder().encode(text).length,
        total: 1,
        seq: 0,
        data: btoa(text),
        ...extra,
    };
}

beforeEach(() => {
    storage.clear();
    global.indexedDB = new IDBFactory();
});

describe("teleport incoming inbox (M-9)", () => {
    test("a transfer completing while no modal is mounted lands in the inbox, is acked, and drains on the next subscribe", async () => {
        const mods = freshModules();
        const { remote } = await pairedRemote(mods);

        // No setIncomingHandler ever called — the modal was never opened.
        const result = await deliverInboundChunk(mods, remote, textFrame("inbox-a", "hello"), 42);
        expect(result).toMatchObject({ kind: "text", text: "hello" });

        // The queue row is acked only after the item is safely in the inbox.
        expect(acks(mods)).toEqual([{ type: "device.ack", queue_id: 42 }]);

        // The modal opened later: subscribing drains the inbox.
        const received = [];
        mods.teleport.setIncomingHandler((item) => received.push(item));
        expect(received).toHaveLength(1);
        expect(received[0]).toMatchObject({ kind: "text", text: "hello" });

        // Drained: a later subscribe does not redeliver the same item.
        const receivedAgain = [];
        mods.teleport.setIncomingHandler((item) => receivedAgain.push(item));
        expect(receivedAgain).toHaveLength(0);
    });

    test("redelivery after completion is deduped but the inbox copy survives", async () => {
        const mods = freshModules();
        const { remote } = await pairedRemote(mods);

        await deliverInboundChunk(mods, remote, textFrame("inbox-b", "hi"), 10);
        // At-least-once redelivery: same transfer, new queue id. Acked but
        // not re-assembled.
        const second = await deliverInboundChunk(mods, remote, textFrame("inbox-b", "hi"), 11);
        expect(second).toBeNull();
        expect(acks(mods).map((a) => a.queue_id)).toEqual([10, 11]);

        // Exactly one inbox copy survives the dedup.
        const received = [];
        mods.teleport.setIncomingHandler((item) => received.push(item));
        expect(received).toHaveLength(1);
        expect(received[0].text).toBe("hi");
    });

    test("a half-assembled transfer survives modal unmount/remount", async () => {
        const mods = freshModules();
        const { remote } = await pairedRemote(mods);
        const base = {
            op: "chunk",
            transfer_id: "inbox-c",
            kind: "text",
            name: "",
            mime: "text/plain",
            size: 11, // "hello " + "world"
            total: 2,
        };

        const firstHandler = [];
        mods.teleport.setIncomingHandler((item) => firstHandler.push(item)); // modal mounted
        expect(
            await deliverInboundChunk(mods, remote, { ...base, seq: 0, data: btoa("hello ") }, 20),
        ).toBeNull(); // still incomplete

        // Modal unmounted: unsubscribing must NOT wipe the half-assembled
        // transfer (it stays module-level for a reopened modal to resume).
        mods.teleport.setIncomingHandler(null);

        const secondHandler = [];
        mods.teleport.setIncomingHandler((item) => secondHandler.push(item)); // remounted
        const done = await deliverInboundChunk(
            mods,
            remote,
            { ...base, seq: 1, data: btoa("world") },
            21,
        );
        expect(done).toMatchObject({ kind: "text", text: "hello world" });
        expect(secondHandler).toHaveLength(1);
        expect(secondHandler[0].text).toBe("hello world");
        expect(firstHandler).toHaveLength(0);
    });

    test("the inbox is bounded: oldest items are evicted first", async () => {
        const mods = freshModules();
        const { remote } = await pairedRemote(mods);

        // 55 completions with no handler attached; the inbox caps at 50.
        for (let i = 0; i < 55; i++) {
            await deliverInboundChunk(mods, remote, textFrame(`inbox-bound-${i}`, String(i)), 1000 + i);
        }
        const received = [];
        mods.teleport.setIncomingHandler((item) => received.push(item));
        expect(received).toHaveLength(50);
        // Drain order is oldest-first; items 0..4 were evicted.
        expect(received[0].text).toBe("5");
        expect(received[49].text).toBe("54");
    });

    describe("stale sweep (module-level timer)", () => {
        // Fake Date + interval timers, but keep setImmediate/nextTick/
        // queueMicrotask real: fake-indexeddb and WebCrypto complete their
        // async work through those.
        const fakeTimers = () =>
            jest.useFakeTimers({
                doNotFake: [
                    "setImmediate",
                    "clearImmediate",
                    "nextTick",
                    "queueMicrotask",
                    "performance",
                ],
            });

        test("evicts half-assembled transfers even with no modal ever mounted", async () => {
            fakeTimers();
            try {
                // Fresh modules AFTER fake timers are installed, so the
                // module-load sweep interval is a fake timer.
                const mods = freshModules();
                const { remote } = await pairedRemote(mods);
                const base = {
                    op: "chunk",
                    transfer_id: "inbox-d",
                    kind: "text",
                    name: "",
                    mime: "text/plain",
                    size: 11,
                    total: 2,
                };
                expect(
                    await deliverInboundChunk(mods, remote, { ...base, seq: 0, data: btoa("hello ") }, 30),
                ).toBeNull();

                // Advance past the 20-minute stale window: the module-level
                // 15 s sweep fires (no modal was ever mounted) and evicts
                // the half-assembled transfer.
                await jest.advanceTimersByTimeAsync(21 * 60 * 1000);

                // The late second chunk can no longer complete the transfer:
                // the entry was evicted, so this chunk starts a new,
                // incomplete one.
                const late = await deliverInboundChunk(
                    mods,
                    remote,
                    { ...base, seq: 1, data: btoa("world") },
                    31,
                );
                expect(late).toBeNull();
                const received = [];
                mods.teleport.setIncomingHandler((item) => received.push(item));
                expect(received).toHaveLength(0);
            } finally {
                jest.useRealTimers();
            }
        });

        test("control: within the stale window the transfer still assembles", async () => {
            fakeTimers();
            try {
                const mods = freshModules();
                const { remote } = await pairedRemote(mods);
                const base = {
                    op: "chunk",
                    transfer_id: "inbox-e",
                    kind: "text",
                    name: "",
                    mime: "text/plain",
                    size: 11,
                    total: 2,
                };
                expect(
                    await deliverInboundChunk(mods, remote, { ...base, seq: 0, data: btoa("hello ") }, 40),
                ).toBeNull();

                await jest.advanceTimersByTimeAsync(60 * 1000); // 1 min < 20 min

                const done = await deliverInboundChunk(
                    mods,
                    remote,
                    { ...base, seq: 1, data: btoa("world") },
                    41,
                );
                expect(done).toMatchObject({ kind: "text", text: "hello world" });
            } finally {
                jest.useRealTimers();
            }
        });
    });
});
