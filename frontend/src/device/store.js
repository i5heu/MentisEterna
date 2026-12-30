// Persisted device identity + paired peers.
//
// The browser is the device: tabs of the same browser share one device
// identity and one peer list.
//
// The device PRIVATE key lives in IndexedDB as non-extractable CryptoKeys
// (L-14/L-11): it is never exported as a JWK and never written to
// localStorage, so script-level reads of web storage cannot exfiltrate it.
// localStorage holds only public data (peer list, display name). The public
// key may stay extractable — it is public — and is kept as a JWK inside the
// IndexedDB record for pairing messages.
//
// Migration: versions that persisted { publicKeyJwk, privateKeyJwk } under
// mentis.device.key are upgraded on the first getOrCreateDevice() call —
// the JWK is imported as non-extractable CryptoKeys into IndexedDB and the
// localStorage entry is then REMOVED. The key material (and therefore the
// fingerprint/device id) is unchanged by the migration. If IndexedDB is
// unavailable, identity load FAILS LOUDLY rather than silently falling back
// to extractable localStorage storage.

import {
    deriveSessionKey,
    fingerprint,
    generateDeviceKeyPair,
    importDevicePrivateKeys,
} from "./crypto.js";

const KEY_STORAGE = "mentis.device.key"; // legacy extractable-JWK entry (migration source only)
const PEERS_STORAGE = "mentis.device.peers.v1";
const NAME_STORAGE = "mentis.device.name";

const IDB_DB_NAME = "mentis-device-identity";
const IDB_DB_VERSION = 1;
const IDB_STORE = "identity";
const IDB_RECORD_KEY = "device";

let cachedDevice = null;
const sessionKeyCache = new Map(); // peer id -> Promise<CryptoKey>

// ---------------------------------------------------------------------------
// IndexedDB identity record
// ---------------------------------------------------------------------------

/** @returns {Promise<IDBDatabase>} rejects loudly when IndexedDB is unavailable */
function openIdentityDB() {
    return new Promise((resolve, reject) => {
        if (typeof indexedDB === "undefined" || indexedDB === null) {
            reject(
                new Error(
                    "IndexedDB is unavailable — refusing to keep the device private key in extractable storage.",
                ),
            );
            return;
        }
        let req;
        try {
            req = indexedDB.open(IDB_DB_NAME, IDB_DB_VERSION);
        } catch (err) {
            reject(err);
            return;
        }
        req.onupgradeneeded = () => {
            const db = req.result;
            if (!db.objectStoreNames.contains(IDB_STORE)) {
                db.createObjectStore(IDB_STORE);
            }
        };
        req.onsuccess = () => resolve(req.result);
        req.onerror = () =>
            reject(req.error || new Error("IndexedDB open failed for the device identity."));
        req.onblocked = () =>
            reject(new Error("IndexedDB open for the device identity was blocked."));
    });
}

/**
 * Load the identity record { publicKeyJwk, privateKeyEcdh, privateKeyEcdsa }
 * from IndexedDB (null when none was stored yet). The private keys come back
 * as non-extractable CryptoKeys. Rejects when IndexedDB is unavailable.
 */
async function loadIdentityRecord() {
    const db = await openIdentityDB();
    try {
        return await new Promise((resolve, reject) => {
            const tx = db.transaction(IDB_STORE, "readonly");
            const req = tx.objectStore(IDB_STORE).get(IDB_RECORD_KEY);
            req.onsuccess = () => resolve(req.result || null);
            req.onerror = () => reject(req.error);
        });
    } finally {
        db.close();
    }
}

/** Persist the identity record. Rejects when IndexedDB is unavailable. */
async function saveIdentityRecord(record) {
    const db = await openIdentityDB();
    try {
        return await new Promise((resolve, reject) => {
            const tx = db.transaction(IDB_STORE, "readwrite");
            tx.objectStore(IDB_STORE).put(record, IDB_RECORD_KEY);
            tx.oncomplete = () => resolve();
            tx.onerror = () => reject(tx.error);
            tx.onabort = () => reject(tx.error);
        });
    } finally {
        db.close();
    }
}

async function deviceFromRecord(record) {
    const id = await fingerprint(record.publicKeyJwk);
    return {
        id,
        publicKeyJwk: record.publicKeyJwk,
        privateKeyEcdh: record.privateKeyEcdh,
        privateKeyEcdsa: record.privateKeyEcdsa,
    };
}

// ---------------------------------------------------------------------------
// Identity load / migration / creation
// ---------------------------------------------------------------------------

/** The legacy localStorage JWK entry, or null when absent/unparseable. */
function readLegacyKeyEntry() {
    let raw;
    try {
        raw = localStorage.getItem(KEY_STORAGE);
    } catch {
        raw = null;
    }
    if (!raw) {
        return null;
    }
    try {
        const parsed = JSON.parse(raw);
        if (parsed && parsed.publicKeyJwk && parsed.privateKeyJwk) {
            return parsed;
        }
    } catch {
        // Corrupt entry: treated as absent.
    }
    return null;
}

/**
 * Migrate the legacy extractable-JWK identity into IndexedDB: import the
 * private JWK as non-extractable CryptoKeys, persist the record FIRST, and
 * only then remove the localStorage copy — the key is never lost
 * mid-migration. Same key material => same fingerprint => same device id.
 */
async function migrateLegacyIdentity(legacy) {
    const { ecdh, ecdsa } = await importDevicePrivateKeys(legacy.privateKeyJwk);
    const record = {
        publicKeyJwk: legacy.publicKeyJwk,
        privateKeyEcdh: ecdh,
        privateKeyEcdsa: ecdsa,
    };
    await saveIdentityRecord(record);
    try {
        localStorage.removeItem(KEY_STORAGE);
    } catch {
        // Best effort: the extractable copy should be gone, but the
        // non-extractable IndexedDB record is already authoritative.
    }
    return deviceFromRecord(record);
}

/**
 * Create a fresh identity. The JWK pair exists only transiently in memory:
 * the private JWK is immediately re-imported as non-extractable CryptoKeys
 * and is never persisted in extractable form.
 */
async function generateIdentity() {
    const { publicKeyJwk, privateKeyJwk } = await generateDeviceKeyPair();
    const { ecdh, ecdsa } = await importDevicePrivateKeys(privateKeyJwk);
    const record = { publicKeyJwk, privateKeyEcdh: ecdh, privateKeyEcdsa: ecdsa };
    await saveIdentityRecord(record);
    return deviceFromRecord(record);
}

/**
 * Get (or lazily create) this device's identity: { id, publicKeyJwk,
 * privateKeyEcdh, privateKeyEcdsa }. id is the SHA-256 fingerprint of the
 * public key; the private keys are non-extractable CryptoKeys held in
 * IndexedDB. Rejects when IndexedDB is unavailable (fail loudly — never a
 * silent fallback to extractable storage).
 */
export async function getOrCreateDevice() {
    if (cachedDevice) {
        return cachedDevice;
    }
    const stored = await loadIdentityRecord();
    if (
        stored &&
        stored.publicKeyJwk &&
        stored.privateKeyEcdh &&
        stored.privateKeyEcdsa
    ) {
        cachedDevice = await deviceFromRecord(stored);
        return cachedDevice;
    }
    const legacy = readLegacyKeyEntry();
    if (legacy) {
        cachedDevice = await migrateLegacyIdentity(legacy);
        return cachedDevice;
    }
    cachedDevice = await generateIdentity();
    return cachedDevice;
}

/** Read the paired-peers list (default []). */
export function listPeers() {
    try {
        const raw = localStorage.getItem(PEERS_STORAGE);
        if (!raw) {
            return [];
        }
        const peers = JSON.parse(raw);
        return Array.isArray(peers) ? peers : [];
    } catch {
        return [];
    }
}

function persistPeers(peers) {
    try {
        localStorage.setItem(PEERS_STORAGE, JSON.stringify(peers));
    } catch {
        // Best-effort: pairing is per-browser and non-critical to persist.
    }
}

/** Add or replace a peer; returns the new peer entry. */
export async function addPeer(name, publicKeyJwk) {
    const id = await fingerprint(publicKeyJwk);
    const peers = listPeers();
    const existing = peers.findIndex((p) => p.id === id);
    const peer = {
        id,
        name,
        publicKeyJwk,
        pairedAt: existing >= 0 ? peers[existing].pairedAt : Date.now(),
    };
    if (existing >= 0) {
        peers[existing] = peer;
    } else {
        peers.push(peer);
    }
    persistPeers(peers);
    sessionKeyCache.delete(id);
    return peer;
}

/** Remove a peer by id; returns true if one was removed. */
export function removePeer(id) {
    const peers = listPeers();
    const next = peers.filter((p) => p.id !== id);
    if (next.length === peers.length) {
        return false;
    }
    persistPeers(next);
    sessionKeyCache.delete(id);
    return true;
}

/** Shared AES session key for a peer, cached per peer id. */
export function sessionKeyForPeer(peer) {
    let cached = sessionKeyCache.get(peer.id);
    if (!cached) {
        cached = getOrCreateDevice().then((me) =>
            deriveSessionKey(me.privateKeyEcdh, peer.publicKeyJwk),
        );
        // Don't cache a rejected promise forever.
        cached.catch(() => sessionKeyCache.delete(peer.id));
        sessionKeyCache.set(peer.id, cached);
    }
    return cached;
}

/** Display name of this device. */
export function getMyName() {
    try {
        return localStorage.getItem(NAME_STORAGE) || "";
    } catch {
        return "";
    }
}

export function setMyName(name) {
    try {
        localStorage.setItem(NAME_STORAGE, name);
    } catch {
        // Best-effort.
    }
}
