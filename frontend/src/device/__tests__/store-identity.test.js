// Device identity storage (L-14/L-11): the private key must live in
// IndexedDB as non-extractable CryptoKeys, never as an extractable JWK in
// localStorage — including after migrating a legacy localStorage identity.
//
// node jest env: localStorage is shimmed in-memory, IndexedDB comes from
// fake-indexeddb (a FRESH IDBFactory per test). store.js caches the device
// at module level, so each test gets a fresh module via
// jest.resetModules() + lazy require.

import { jest } from "@jest/globals";
import { IDBFactory } from "fake-indexeddb";
import {
    decryptJSON,
    deriveSessionKey,
    encryptJSON,
    fingerprint,
    generateDeviceKeyPair,
    signPayload,
    verifyPayload,
} from "../crypto.js";

const storage = new Map();
global.localStorage = {
    getItem: (k) => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: (k) => storage.delete(k),
    clear: () => storage.clear(),
};

const KEY_STORAGE = "mentis.device.key";

function freshStore() {
    jest.resetModules();
    return require("../store.js");
}

beforeEach(() => {
    storage.clear();
    global.indexedDB = new IDBFactory();
});

describe("device identity in IndexedDB", () => {
    test("a fresh identity is stored as non-extractable CryptoKeys, never in localStorage", async () => {
        const store = freshStore();
        const me = await store.getOrCreateDevice();

        expect(me.id).toMatch(/^[0-9a-f]{64}$/);
        expect(me.id).toBe(await fingerprint(me.publicKeyJwk));

        // Two algorithm-bound CryptoKeys (ECDH derive + ECDSA sign), both
        // non-extractable.
        expect(me.privateKeyEcdh.type).toBe("private");
        expect(me.privateKeyEcdh.algorithm.name).toBe("ECDH");
        expect(me.privateKeyEcdh.usages).toContain("deriveKey");
        expect(me.privateKeyEcdh.extractable).toBe(false);
        expect(me.privateKeyEcdsa.type).toBe("private");
        expect(me.privateKeyEcdsa.algorithm.name).toBe("ECDSA");
        expect(me.privateKeyEcdsa.usages).toContain("sign");
        expect(me.privateKeyEcdsa.extractable).toBe(false);

        // The whole point: the private key cannot be exported back to JWK.
        await expect(
            crypto.subtle.exportKey("jwk", me.privateKeyEcdh),
        ).rejects.toThrow();
        await expect(
            crypto.subtle.exportKey("jwk", me.privateKeyEcdsa),
        ).rejects.toThrow();

        // No extractable copy in localStorage.
        expect(localStorage.getItem(KEY_STORAGE)).toBeNull();
        // The device object exposes no private JWK at all.
        expect(me.privateKeyJwk).toBeUndefined();
    });

    test("ECDH and ECDSA round-trips work with the stored CryptoKeys", async () => {
        const store = freshStore();
        const me = await store.getOrCreateDevice();
        const remote = await generateDeviceKeyPair();

        // ECDH: session key derived from the non-extractable CryptoKey
        // interoperates with the remote side's JWK-derived key.
        const mySide = await deriveSessionKey(me.privateKeyEcdh, remote.publicKeyJwk);
        const remoteSide = await deriveSessionKey(remote.privateKeyJwk, me.publicKeyJwk);
        const secret = { hello: "device", n: 1 };
        const ciphertext = await encryptJSON(mySide, secret);
        expect(await decryptJSON(remoteSide, ciphertext)).toEqual(secret);

        // ECDSA: signatures from the non-extractable CryptoKey verify
        // against the public JWK.
        const payload = {
            kind: "pair.request",
            v: 1,
            request_id: "req-1",
            name: "Dev",
            id: me.id,
            pub: me.publicKeyJwk,
        };
        const sig = await signPayload(me.privateKeyEcdsa, payload);
        expect(await verifyPayload(me.publicKeyJwk, payload, sig)).toBe(true);
    });

    test("the identity persists across reloads (module reset) with the same id and usable keys", async () => {
        const first = freshStore();
        const me1 = await first.getOrCreateDevice();

        // Simulate a reload: fresh module (cache cleared), same IndexedDB.
        const second = freshStore();
        const me2 = await second.getOrCreateDevice();

        expect(me2.id).toBe(me1.id);
        expect(me2.publicKeyJwk).toEqual(me1.publicKeyJwk);
        expect(me2.privateKeyEcdsa.extractable).toBe(false);
        expect(me2.privateKeyEcdh.extractable).toBe(false);

        // Keys retrieved from IndexedDB are fully usable.
        const payload = {
            kind: "pair.request",
            v: 1,
            request_id: "req-2",
            name: "Dev",
            id: me2.id,
            pub: me2.publicKeyJwk,
        };
        const sig = await signPayload(me2.privateKeyEcdsa, payload);
        expect(await verifyPayload(me2.publicKeyJwk, payload, sig)).toBe(true);

        const remote = await generateDeviceKeyPair();
        const mySide = await deriveSessionKey(me2.privateKeyEcdh, remote.publicKeyJwk);
        const remoteSide = await deriveSessionKey(remote.privateKeyJwk, me2.publicKeyJwk);
        const ciphertext = await encryptJSON(remoteSide, { ping: true });
        expect(await decryptJSON(mySide, ciphertext)).toEqual({ ping: true });
    });

    test("migration moves a legacy localStorage JWK identity into IndexedDB and deletes the localStorage copy", async () => {
        // Legacy state: extractable JWKs persisted under mentis.device.key.
        const legacy = await generateDeviceKeyPair();
        const expectedId = await fingerprint(legacy.publicKeyJwk);
        localStorage.setItem(
            KEY_STORAGE,
            JSON.stringify({
                publicKeyJwk: legacy.publicKeyJwk,
                privateKeyJwk: legacy.privateKeyJwk,
            }),
        );

        const store = freshStore();
        const me = await store.getOrCreateDevice();

        // Same key material => same fingerprint => same device id.
        expect(me.id).toBe(expectedId);
        expect(me.publicKeyJwk).toEqual(legacy.publicKeyJwk);

        // The extractable localStorage copy is gone.
        expect(localStorage.getItem(KEY_STORAGE)).toBeNull();

        // The migrated keys are non-extractable CryptoKeys.
        expect(me.privateKeyEcdh.extractable).toBe(false);
        expect(me.privateKeyEcdsa.extractable).toBe(false);
        await expect(
            crypto.subtle.exportKey("jwk", me.privateKeyEcdsa),
        ).rejects.toThrow();

        // Same key material: signatures verify against the legacy public
        // key, and session keys match the legacy JWK derivation.
        const payload = {
            kind: "pair.request",
            v: 1,
            request_id: "req-3",
            name: "Dev",
            id: me.id,
            pub: me.publicKeyJwk,
        };
        const sig = await signPayload(me.privateKeyEcdsa, payload);
        expect(await verifyPayload(legacy.publicKeyJwk, payload, sig)).toBe(true);

        const remote = await generateDeviceKeyPair();
        const migratedSide = await deriveSessionKey(me.privateKeyEcdh, remote.publicKeyJwk);
        const legacySide = await deriveSessionKey(legacy.privateKeyJwk, remote.publicKeyJwk);
        const ciphertext = await encryptJSON(legacySide, { migrated: true });
        expect(await decryptJSON(migratedSide, ciphertext)).toEqual({ migrated: true });

        // After another reload the identity comes from IndexedDB (the
        // localStorage entry is gone) with the same id.
        const reloaded = freshStore();
        const me2 = await reloaded.getOrCreateDevice();
        expect(me2.id).toBe(expectedId);
        expect(localStorage.getItem(KEY_STORAGE)).toBeNull();
    });

    test("fails loudly when IndexedDB is unavailable — even with a legacy localStorage key present", async () => {
        const legacy = await generateDeviceKeyPair();
        localStorage.setItem(
            KEY_STORAGE,
            JSON.stringify({
                publicKeyJwk: legacy.publicKeyJwk,
                privateKeyJwk: legacy.privateKeyJwk,
            }),
        );
        global.indexedDB = undefined;

        const store = freshStore();
        // No silent fallback to the extractable localStorage copy.
        await expect(store.getOrCreateDevice()).rejects.toThrow(/IndexedDB/);
        // ...and the legacy entry is left untouched (nothing destroyed).
        expect(localStorage.getItem(KEY_STORAGE)).not.toBeNull();
    });
});
