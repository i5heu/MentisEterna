// Pairing handshake (mutual-consent) + teleport channel gate — node jest env.
//
// store.js persists peers to localStorage (shimmed in-memory here) and the
// device identity to IndexedDB (fake-indexeddb here). api.js is mocked
// (teleport.js imports sendLiveMessage from it), so the tests drive the
// handshake purely through the module functions and the captured relayed
// messages.

import { indexedDB } from "fake-indexeddb";

const storage = new Map();
global.localStorage = {
    getItem: (k) => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
    clear: () => storage.clear(),
};
global.indexedDB = indexedDB;

import { jest } from "@jest/globals";
import {
    fingerprint,
    generateDeviceKeyPair,
    signPayload,
    verifyPayload,
} from "../crypto.js";
import { getOrCreateDevice, listPeers } from "../store.js";
import {
    cancelPairing,
    handleDeviceMsg,
    handleDeviceStatus,
    pairingState,
    pendingPairRequests,
    respondToPairRequest,
    sendPairRequest,
} from "../teleport.js";
import { sendLiveMessage } from "../../liveEvents.js";

// teleport.js subscribes to inbound frames through the bus at module load;
// the mock keeps those subscriptions inert (no real connection exists in
// the jest env) while capturing every outbound envelope.
import { sendDeviceHello } from "../../liveEvents.js";

jest.mock("../../liveEvents.js", () => ({
    sendLiveMessage: jest.fn(),
    sendDeviceHello: jest.fn(),
    onDeviceMsg: jest.fn(() => () => {}),
    onDeviceStatus: jest.fn(() => () => {}),
}));

function lastSent() {
    const calls = sendLiveMessage.mock.calls;
    return calls[calls.length - 1][0];
}

function sentMessages() {
    return sendLiveMessage.mock.calls.map(([payload]) => payload);
}

function sentCount() {
    return sendLiveMessage.mock.calls.length;
}

async function deliverPairingMsg(fromDeviceId, msg) {
    return handleDeviceMsg({
        type: "device.msg",
        from_device_id: fromDeviceId,
        channel: "pairing",
        data: JSON.stringify(msg),
    });
}

describe("device pairing handshake", () => {
    beforeEach(() => {
        storage.clear();
        sendLiveMessage.mockClear();
        pendingPairRequests.value.splice(0);
        pairingState.value = null;
    });

    test("scan -> target confirmation -> accept connects both devices", async () => {
        const requester = await getOrCreateDevice(); // this browser's device
        const target = await generateDeviceKeyPair(); // the QR-code device
        const targetId = await fingerprint(target.publicKeyJwk);
        const targetPayload = {
            v: 1,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        };

        // Requester pastes/scans the target's code and starts pairing.
        const requestId = await sendPairRequest(targetPayload);
        expect(pairingState.value).toMatchObject({
            state: "pending",
            targetId,
        });

        // Relayed request: signed, addressed to the target, claims requester id.
        expect(lastSent()).toMatchObject({
            type: "device.msg",
            to_device_id: targetId,
            channel: "pairing",
        });
        const requestMsg = JSON.parse(lastSent().data);
        expect(requestMsg).toMatchObject({
            kind: "pair.request",
            request_id: requestId,
            id: requester.id,
            name: "Device", // no stored name -> fallback
        });
        expect(typeof requestMsg.sig).toBe("string");
        expect(
            await verifyPayload(requester.publicKeyJwk, requestMsg, requestMsg.sig),
        ).toBe(true);

        // Target receives the request -> confirmation prompt appears.
        await deliverPairingMsg(requester.id, requestMsg);
        expect(pendingPairRequests.value).toHaveLength(1);
        expect(pendingPairRequests.value[0]).toMatchObject({
            requestId,
            name: "Device",
            id: requester.id,
        });

        // Target accepts -> persists the requester as a peer, replies, and
        // re-announces so presence converges in both directions.
        await respondToPairRequest(requestId, true);
        expect(listPeers().some((p) => p.id === requester.id)).toBe(true);
        const localResponse = sentMessages()
            .filter((m) => m.type === "device.msg" && m.data)
            .map((m) => JSON.parse(m.data))
            .find((d) => d.kind === "pair.response");
        expect(localResponse).toMatchObject({
            kind: "pair.response",
            request_id: requestId,
            accepted: true,
        });
        // M-5/M-6: re-announce now goes through sendDeviceHello (which
        // includes the PoP signature), not a raw device.hello via
        // sendLiveMessage.
        expect(sendDeviceHello).toHaveBeenCalled();
        // The emitted accept is self-consistent (id = fingerprint(pub), sig
        // verifies against its own pub).
        expect(localResponse.id).toBe(
            await fingerprint(localResponse.pub),
        );
        expect(
            await verifyPayload(localResponse.pub, localResponse, localResponse.sig),
        ).toBe(true);

        // This simulation shares one identity store, so the local response
        // authenticates as the requester — NOT as the requested device. The
        // requester must reject it: a response that does not authenticate as
        // the exact device asked for is dropped.
        await deliverPairingMsg(localResponse.id, localResponse);
        expect(pairingState.value.state).toBe("error");
        expect(pairingState.value.error).toMatch(/did not match/);
        expect(listPeers().some((p) => p.id === targetId)).toBe(false);

        // Now the real target accepts: a response signed with the target's
        // private key, claiming the target's id.
        const realResponse = {
            kind: "pair.response",
            v: 1,
            request_id: requestId,
            accepted: true,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        };
        realResponse.sig = await signPayload(
            target.privateKeyJwk,
            realResponse,
        );
        await deliverPairingMsg(targetId, realResponse);

        // Single confirmation connects BOTH directions.
        expect(pairingState.value.state).toBe("accepted");
        expect(pairingState.value.targetId).toBe(targetId);
        expect(listPeers().some((p) => p.id === targetId)).toBe(true);
    });

    test("re-pairing an already-paired peer auto-accepts without a prompt", async () => {
        const requester = await getOrCreateDevice();
        const responseCountBefore = sendLiveMessage.mock.calls.length;

        // First pairing: prompt, accept, both sides paired.
        const firstRequest = {
            kind: "pair.request",
            v: 1,
            request_id: "re-pair-1",
            name: "Laptop",
            id: requester.id,
            pub: requester.publicKeyJwk,
        };
        firstRequest.sig = await signPayload(requester.privateKeyEcdsa, firstRequest);
        await deliverPairingMsg(requester.id, firstRequest);
        expect(pendingPairRequests.value).toHaveLength(1);
        await respondToPairRequest("re-pair-1", true);
        expect(listPeers().some((p) => p.id === requester.id)).toBe(true);

        // Second request from the SAME device (e.g. the other side lost its
        // half of the pairing): accepted silently — no stale prompt noise.
        const secondRequest = {
            kind: "pair.request",
            v: 1,
            request_id: "re-pair-2",
            name: "Laptop",
            id: requester.id,
            pub: requester.publicKeyJwk,
        };
        secondRequest.sig = await signPayload(requester.privateKeyEcdsa, secondRequest);
        await deliverPairingMsg(requester.id, secondRequest);
        expect(pendingPairRequests.value).toHaveLength(0);

        const responses = sendLiveMessage.mock.calls
            .slice(responseCountBefore)
            .map((c) => c[0])
            .filter((m) => m.type === "device.msg" && m.channel === "pairing")
            .map((m) => JSON.parse(m.data))
            .filter((d) => d.kind === "pair.response");
        const auto = responses.find((r) => r.request_id === "re-pair-2");
        expect(auto).toMatchObject({ accepted: true, request_id: "re-pair-2" });
        expect(
            await verifyPayload(requester.publicKeyJwk, auto, auto.sig),
        ).toBe(true);
    });

    test("decline leaves both sides unpaired", async () => {
        const requester = await getOrCreateDevice();
        const target = await generateDeviceKeyPair();
        const targetId = await fingerprint(target.publicKeyJwk);

        await sendPairRequest({
            v: 1,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        });
        const requestMsg = JSON.parse(lastSent().data);

        await deliverPairingMsg(requester.id, requestMsg);
        expect(pendingPairRequests.value).toHaveLength(1);

        await respondToPairRequest(requestMsg.request_id, false);
        expect(listPeers().length).toBe(0); // target never added the requester
        const responseMsg = JSON.parse(lastSent().data);
        expect(responseMsg).toMatchObject({
            kind: "pair.response",
            accepted: false,
        });
        // Declines are signed too — an unsigned decline would let a forger
        // cancel a pending prompt with a known request_id.
        expect(typeof responseMsg.sig).toBe("string");

        // This simulation shares one identity store, so the local decline
        // authenticates as the requester — NOT as the requested device — and
        // the requester must reject it (the same artifact as the accept
        // test above): the pending prompt survives.
        await deliverPairingMsg(responseMsg.id, responseMsg);
        expect(pairingState.value.state).toBe("pending");

        // The real target declines: a response signed with the target's
        // private key, claiming the target's id.
        const realDecline = {
            kind: "pair.response",
            v: 1,
            request_id: requestMsg.request_id,
            accepted: false,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        };
        realDecline.sig = await signPayload(target.privateKeyJwk, realDecline);
        await deliverPairingMsg(targetId, realDecline);

        expect(pairingState.value.state).toBe("declined");
        expect(listPeers().length).toBe(0); // requester never added the target
    });

    test("unsigned or forged declines do not cancel the pending prompt", async () => {
        const target = await generateDeviceKeyPair();
        const targetId = await fingerprint(target.publicKeyJwk);

        const requestId = await sendPairRequest({
            v: 1,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        });
        expect(pairingState.value.state).toBe("pending");

        // Unsigned decline carrying the known request_id (the pre-fix
        // forgery): rejected, prompt stays pending.
        await deliverPairingMsg(targetId, {
            kind: "pair.response",
            v: 1,
            request_id: requestId,
            accepted: false,
        });
        expect(pairingState.value.state).toBe("pending");

        // Forged decline: signed by an attacker key but claiming the
        // target's id — the pub does not hash to the claimed id.
        const attacker = await generateDeviceKeyPair();
        const forged = {
            kind: "pair.response",
            v: 1,
            request_id: requestId,
            accepted: false,
            name: "Dev B",
            id: targetId,
            pub: attacker.publicKeyJwk,
        };
        forged.sig = await signPayload(attacker.privateKeyJwk, forged);
        await deliverPairingMsg(targetId, forged);
        expect(pairingState.value.state).toBe("pending");

        // A properly signed decline from the real target cancels the prompt.
        const decline = {
            kind: "pair.response",
            v: 1,
            request_id: requestId,
            accepted: false,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        };
        decline.sig = await signPayload(target.privateKeyJwk, decline);
        await deliverPairingMsg(targetId, decline);
        expect(pairingState.value.state).toBe("declined");
        expect(listPeers().length).toBe(0);
    });

    test("a forged cancel does not close the target's confirmation prompt", async () => {
        const requester = await getOrCreateDevice();
        const requestMsg = {
            kind: "pair.request",
            v: 1,
            request_id: "cancel-forge-1",
            name: "Laptop",
            id: requester.id,
            pub: requester.publicKeyJwk,
        };
        requestMsg.sig = await signPayload(requester.privateKeyEcdsa, requestMsg);
        await deliverPairingMsg(requester.id, requestMsg);
        expect(pendingPairRequests.value).toHaveLength(1);

        // Unsigned cancel with the known request_id: prompt stays open.
        await deliverPairingMsg(requester.id, {
            kind: "pair.response",
            v: 1,
            request_id: "cancel-forge-1",
            accepted: false,
        });
        expect(pendingPairRequests.value).toHaveLength(1);

        // Cancel signed by an ATTACKER key (claiming the requester's id):
        // the signature must verify against the key the original request
        // carried, not against a key the cancel itself supplies.
        const attacker = await generateDeviceKeyPair();
        const forged = {
            kind: "pair.response",
            v: 1,
            request_id: "cancel-forge-1",
            accepted: false,
            name: "Laptop",
            id: requester.id,
            pub: attacker.publicKeyJwk,
        };
        forged.sig = await signPayload(attacker.privateKeyJwk, forged);
        await deliverPairingMsg(requester.id, forged);
        expect(pendingPairRequests.value).toHaveLength(1);

        // The real requester's signed cancel closes the prompt.
        const cancel = {
            kind: "pair.response",
            v: 1,
            request_id: "cancel-forge-1",
            accepted: false,
            name: "Laptop",
            id: requester.id,
            pub: requester.publicKeyJwk,
        };
        cancel.sig = await signPayload(requester.privateKeyEcdsa, cancel);
        await deliverPairingMsg(requester.id, cancel);
        expect(pendingPairRequests.value).toHaveLength(0);
        expect(listPeers().length).toBe(0);
    });

    test("forged pair.request is ignored (id/pub mismatch, sender spoof, bad sig)", async () => {
        const requester = await getOrCreateDevice();
        const attacker = await generateDeviceKeyPair();
        const attackerId = await fingerprint(attacker.publicKeyJwk);

        // Case 1: claimed id does not match the advertised key's fingerprint,
        // even though the signature is valid for that (inconsistent) payload.
        const inconsistent = {
            kind: "pair.request",
            v: 1,
            request_id: "evil-1",
            name: "Impostor",
            id: "a".repeat(64),
            pub: attacker.publicKeyJwk,
        };
        inconsistent.sig = await signPayload(attacker.privateKeyJwk, inconsistent);
        await deliverPairingMsg(attackerId, inconsistent);
        expect(pendingPairRequests.value).toHaveLength(0);

        // Case 2: consistent id + valid signature, but the server-stamped
        // from_device_id does not match the claimed id (spoofed sender).
        const spoofed = {
            kind: "pair.request",
            v: 1,
            request_id: "evil-2",
            name: "Impostor",
            id: attackerId,
            pub: attacker.publicKeyJwk,
        };
        spoofed.sig = await signPayload(attacker.privateKeyJwk, spoofed);
        await deliverPairingMsg(requester.id, spoofed);
        expect(pendingPairRequests.value).toHaveLength(0);

        // Case 3: garbage signature.
        const badSig = {
            kind: "pair.request",
            v: 1,
            request_id: "evil-3",
            name: "Impostor",
            id: attackerId,
            pub: attacker.publicKeyJwk,
            sig: "AAAA",
        };
        await deliverPairingMsg(attackerId, badSig);
        expect(pendingPairRequests.value).toHaveLength(0);
    });

    test("requester cancel closes the target's prompt", async () => {
        const requester = await getOrCreateDevice();
        const target = await generateDeviceKeyPair();
        const targetId = await fingerprint(target.publicKeyJwk);

        await sendPairRequest({
            v: 1,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        });
        const requestMsg = JSON.parse(lastSent().data);
        await deliverPairingMsg(requester.id, requestMsg);
        expect(pendingPairRequests.value).toHaveLength(1);

        await cancelPairing();
        expect(pairingState.value).toBeNull();
        const cancelMsg = JSON.parse(lastSent().data);
        expect(cancelMsg).toMatchObject({
            kind: "pair.response",
            accepted: false,
            request_id: requestMsg.request_id,
        });
        // The cancel is signed by the requester — an unsigned cancel would
        // let a forger close the target's prompt with a known request_id.
        expect(
            await verifyPayload(requester.publicKeyJwk, cancelMsg, cancelMsg.sig),
        ).toBe(true);

        // Target receives the cancel -> prompt closes, nothing paired.
        await deliverPairingMsg(requester.id, cancelMsg);
        expect(pendingPairRequests.value).toHaveLength(0);
        expect(listPeers().length).toBe(0);
    });

    test("requester times out when the target never responds", async () => {
        jest.useFakeTimers();
        try {
            const target = await generateDeviceKeyPair();
            const targetId = await fingerprint(target.publicKeyJwk);
            const requestId = await sendPairRequest({
                v: 1,
                name: "Dev B",
                id: targetId,
                pub: target.publicKeyJwk,
            });
            expect(pairingState.value.state).toBe("pending");

            // The relay confirmed the request reached the target; the target
            // itself never answers.
            handleDeviceStatus({
                type: "device.status",
                client_msg_id: requestId,
                status: "delivered",
            });

            jest.advanceTimersByTime(61 * 1000);
            expect(pairingState.value.state).toBe("error");
            expect(pairingState.value.error).toMatch(/No response/);
        } finally {
            jest.useRealTimers();
        }
    });

    test("a refused pairing request fails fast instead of timing out", async () => {
        const target = await generateDeviceKeyPair();
        const targetId = await fingerprint(target.publicKeyJwk);
        const requestId = await sendPairRequest({
            v: 1,
            name: "Dev B",
            id: targetId,
            pub: target.publicKeyJwk,
        });
        expect(pairingState.value.state).toBe("pending");

        // The pairing channel is live-only: an offline target refuses
        // immediately, and the pending state errors out right away.
        handleDeviceStatus({
            type: "device.status",
            client_msg_id: requestId,
            status: "refused",
            error: "device is offline (channel is delivered live only)",
        });
        // The refusal settles the status promise on the microtask queue.
        await new Promise((r) => setTimeout(r, 0));
        expect(pairingState.value.state).toBe("error");
        expect(pairingState.value.error).toMatch(/offline/);
    });

    test("a dead relay (no confirmation) errors the pending pairing", async () => {
        jest.useFakeTimers();
        try {
            const target = await generateDeviceKeyPair();
            const targetId = await fingerprint(target.publicKeyJwk);
            await sendPairRequest({
                v: 1,
                name: "Dev B",
                id: targetId,
                pub: target.publicKeyJwk,
            });
            expect(pairingState.value.state).toBe("pending");

            // No device.status ever arrives — after the confirmation window
            // the pending pairing fails with a connection-flavored error.
            await jest.advanceTimersByTimeAsync(16 * 1000);
            expect(pairingState.value.state).toBe("error");
            expect(pairingState.value.error).toMatch(/confirmation/i);
        } finally {
            jest.useRealTimers();
        }
    });

    test("self-pairing is rejected before anything is sent", async () => {
        const me = await getOrCreateDevice();
        const before = sentCount();
        await expect(
            sendPairRequest({
                v: 1,
                name: "Me",
                id: me.id,
                pub: me.publicKeyJwk,
            }),
        ).rejects.toThrow(/own pairing code/);
        expect(sentCount()).toBe(before);
        expect(pairingState.value).toBeNull();
    });

    test("teleport frames from unpaired senders are ignored", async () => {
        const stranger = await generateDeviceKeyPair();
        const result = await handleDeviceMsg({
            type: "device.msg",
            from_device_id: await fingerprint(stranger.publicKeyJwk),
            channel: "teleport",
            data: "AAAA",
        });
        expect(result).toBeNull();
    });
});
