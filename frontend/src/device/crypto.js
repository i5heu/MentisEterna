// WebCrypto E2E primitives for the device channel.
//
// ECDH P-256 key agreement + AES-GCM-256 payload encryption. P-256 is used
// because crypto.subtle X25519 support is not universal across browsers;
// P-256 is supported everywhere. All exports are pure functions over the
// WebCrypto API — no DOM, no localStorage, no IndexedDB — so this module
// runs under the node jest environment as-is.
//
// Private-key arguments accept EITHER a JWK object OR a CryptoKey (the
// store keeps the device private key as non-extractable CryptoKeys in
// IndexedDB — L-14/L-11 — and passes those here directly).

const ECDH_PARAMS = { name: "ECDH", namedCurve: "P-256" };
const ECDSA_PARAMS = { name: "ECDSA", namedCurve: "P-256" };
const AES_PARAMS = { name: "AES-GCM", length: 256 };
const IV_BYTES = 12;

/**
 * Generate a fresh ECDH P-256 keypair, exported as JWK objects.
 *
 * The private JWK this returns is EXTRACTABLE key material: it must exist
 * only transiently in memory (test peers, or the moment of identity
 * creation inside store.js, which immediately re-imports it as
 * non-extractable CryptoKeys via importDevicePrivateKeys). It must never be
 * persisted — that is what IndexedDB storage in store.js is for.
 */
export async function generateDeviceKeyPair() {
    const pair = await crypto.subtle.generateKey(ECDH_PARAMS, true, ["deriveKey"]);
    const [publicKeyJwk, privateKeyJwk] = await Promise.all([
        crypto.subtle.exportKey("jwk", pair.publicKey),
        crypto.subtle.exportKey("jwk", pair.privateKey),
    ]);
    return { publicKeyJwk, privateKeyJwk };
}

// A JWK is a plain object with a string kty member; a CryptoKey is not.
// Private-key parameters throughout this module accept either form so the
// store can hand over the non-extractable CryptoKeys it keeps in IndexedDB.
function isJwk(key) {
    return !!key && typeof key === "object" && typeof key.kty === "string";
}

// WebCrypto exports JWKs with a key_ops member derived from the generating
// algorithm (e.g. ["deriveKey"] for ECDH keys). Importing that same key
// material under a second algorithm (ECDSA) with different usages fails the
// key_ops check, so the member is stripped — the key material itself is
// algorithm-neutral.
function withoutKeyOps(jwk) {
    const { key_ops: _key_ops, ...clean } = jwk;
    return clean;
}

/** Private key as an ECDH CryptoKey (imported from JWK when needed). */
async function asEcdhPrivateKey(key) {
    if (!isJwk(key)) {
        return key; // already a CryptoKey (e.g. non-extractable, from IndexedDB)
    }
    return crypto.subtle.importKey("jwk", withoutKeyOps(key), ECDH_PARAMS, false, [
        "deriveKey",
    ]);
}

/** Private key as an ECDSA CryptoKey (imported from JWK when needed). */
async function asEcdsaPrivateKey(key) {
    if (!isJwk(key)) {
        return key; // already a CryptoKey (e.g. non-extractable, from IndexedDB)
    }
    return crypto.subtle.importKey("jwk", withoutKeyOps(key), ECDSA_PARAMS, false, [
        "sign",
    ]);
}

/**
 * Import JWK private key material as TWO non-extractable CryptoKeys: one
 * ECDH (deriveKey) and one ECDSA (sign). A CryptoKey is bound to a single
 * algorithm, and the device key serves both key agreement and identity
 * signatures, so both imports are needed. The resulting keys cannot be
 * exported back to JWK — this is the form store.js persists in IndexedDB.
 */
export async function importDevicePrivateKeys(privateKeyJwk) {
    const clean = withoutKeyOps(privateKeyJwk);
    const [ecdh, ecdsa] = await Promise.all([
        crypto.subtle.importKey("jwk", clean, ECDH_PARAMS, false, ["deriveKey"]),
        crypto.subtle.importKey("jwk", clean, ECDSA_PARAMS, false, ["sign"]),
    ]);
    return { ecdh, ecdsa };
}

/**
 * Derive the shared AES-GCM-256 session key from one device's private key
 * (JWK or CryptoKey) and the other's public key JWK. ECDH is commutative,
 * so both sides of a pairing derive the same key:
 * deriveSessionKey(A_priv, B_pub) === deriveSessionKey(B_priv, A_pub).
 */
export async function deriveSessionKey(privateKey, publicKeyJwk) {
    const priv = await asEcdhPrivateKey(privateKey);
    const pub = await crypto.subtle.importKey(
        "jwk",
        publicKeyJwk,
        ECDH_PARAMS,
        false,
        [],
    );
    return crypto.subtle.deriveKey(
        { name: "ECDH", public: pub },
        priv,
        AES_PARAMS,
        false,
        ["encrypt", "decrypt"],
    );
}

/**
 * RFC 7638 canonical form of a P-256 public JWK: ONLY the required members
 * {crv, kty, x, y}, with lexicographically sorted member names and no
 * whitespace. crv < kty < x < y is already lexicographic order, so the
 * object literal below serializes to exactly the canonical string.
 *
 * Aliased serializations of the same key (extra members like ext/key_ops/
 * alg, different member order, different whitespace) all reduce to these
 * same bytes — which is what makes the fingerprint canonical over the key
 * material rather than over one particular JSON serialization.
 */
export function canonicalJwkString(publicKeyJwk) {
    return JSON.stringify({
        crv: publicKeyJwk.crv,
        kty: publicKeyJwk.kty,
        x: publicKeyJwk.x,
        y: publicKeyJwk.y,
    });
}

/**
 * Stable per-device routing id: SHA-256 over the RFC 7638 canonical
 * public-JWK bytes (JWK thumbprint), hex-encoded. Any serialization of the
 * same key yields the same id.
 *
 * NOTE: this differs from the legacy SHA-256 over JSON.stringify(jwk), so
 * device ids change across the upgrade and existing pairings must be
 * re-established. signDeviceHello sends the same canonical bytes as
 * public_key_jwk, which keeps the server's raw-bytes fingerprint check
 * (it hashes the exact string the client sends) consistent with this id.
 */
export async function fingerprint(publicKeyJwk) {
    const digest = await crypto.subtle.digest(
        "SHA-256",
        new TextEncoder().encode(canonicalJwkString(publicKeyJwk)),
    );
    return [...new Uint8Array(digest)]
        .map((b) => b.toString(16).padStart(2, "0"))
        .join("");
}

/** Encrypt a JSON-serializable object -> base64(iv || ciphertext). */
export async function encryptJSON(key, obj) {
    const iv = crypto.getRandomValues(new Uint8Array(IV_BYTES));
    const pt = new TextEncoder().encode(JSON.stringify(obj));
    const ct = await crypto.subtle.encrypt({ name: "AES-GCM", iv }, key, pt);
    const out = new Uint8Array(IV_BYTES + ct.byteLength);
    out.set(iv, 0);
    out.set(new Uint8Array(ct), IV_BYTES);
    return bufToB64(out);
}

/** Decrypt base64(iv || ciphertext) -> parsed JSON object. */
export async function decryptJSON(key, dataB64) {
    const raw = b64ToBuf(dataB64);
    const iv = raw.slice(0, IV_BYTES);
    const ct = raw.slice(IV_BYTES);
    const pt = await crypto.subtle.decrypt({ name: "AES-GCM", iv }, key, ct);
    return JSON.parse(new TextDecoder().decode(pt));
}

/** Uint8Array -> standard base64 string. */
export function bufToB64(u8) {
    let bin = "";
    for (let i = 0; i < u8.length; i++) {
        bin += String.fromCharCode(u8[i]);
    }
    return btoa(bin);
}

/** Standard base64 string -> Uint8Array. */
export function b64ToBuf(b64) {
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
        out[i] = bin.charCodeAt(i);
    }
    return out;
}

/**
 * Canonical bytes a pairing payload is signed over. Both sides rebuild that
 * exact object from the parsed fields, so key order is deterministic
 * regardless of the wire representation (and unknown extra fields are
 * excluded).
 *
 * Security (L-7): the signed set includes kind, request_id and accepted, not
 * just {v, name, id, pub}. Previously a captured pair.request signature
 * verified byte-identically for a forged pair.response{accepted:true} with a
 * fresh request_id — cross-ceremony signature replay (live-proven). With the
 * ceremony fields signed, a request signature can no longer replay as a
 * response (kind differs), nor across request ids, nor as an accept vs a
 * decline (accepted differs). Old-format signatures simply fail verification.
 */
function pairingCanonicalBytes(payload) {
    return new TextEncoder().encode(
        JSON.stringify({
            v: payload.v,
            kind: payload.kind,
            request_id: payload.request_id,
            accepted: payload.accepted === true,
            name: payload.name,
            id: payload.id,
            pub: payload.pub,
        }),
    );
}

/**
 * ECDSA-SHA-256 signature over a pairing payload, using this device's P-256
 * private key (JWK or CryptoKey). The same key material serves ECDH (key
 * agreement) and ECDSA (identity) via separate algorithm imports; the
 * pairing messages themselves are not secret, but the signature proves the
 * sender holds the private key matching the advertised public key — the
 * trust anchor of the confirmation flow (an attacker who claims a device id
 * cannot impersonate it).
 */
export async function signPayload(privateKey, payload) {
    const key = await asEcdsaPrivateKey(privateKey);
    const sig = await crypto.subtle.sign(
        { name: "ECDSA", hash: "SHA-256" },
        key,
        pairingCanonicalBytes(payload),
    );
    return bufToB64(new Uint8Array(sig));
}

/**
 * Sign a device.hello proof-of-possession payload (M-5/M-6). The server sends
 * a per-connection nonce in live.ready; the client signs
 * "mentis-device-hello-v1|device_id|nonce" with its ECDSA private key.
 * The server verifies the signature against the public key whose SHA-256
 * fingerprint matches the claimed device id — without this, any session
 * holder could claim any device id.
 *
 * @returns {{ publicKeyJwk: string, signature: string }} — publicKeyJwk is
 * the exact JSON string whose SHA-256 fingerprint is the device id (the
 * server hashes these same bytes): the RFC 7638 canonical serialization
 * from canonicalJwkString, identical to what fingerprint() hashes.
 * signature is base64(r||s).
 */
export async function signDeviceHello(privateKey, publicKeyJwk, deviceId, nonce) {
    const payload = `mentis-device-hello-v1|${deviceId}|${nonce}`;
    const key = await asEcdsaPrivateKey(privateKey);
    const sig = await crypto.subtle.sign(
        { name: "ECDSA", hash: "SHA-256" },
        key,
        new TextEncoder().encode(payload),
    );
    return {
        publicKeyJwk: canonicalJwkString(publicKeyJwk),
        signature: bufToB64(new Uint8Array(sig)),
    };
}

/**
 * Verify an ECDSA-SHA-256 signature over a pairing payload against the
 * advertised public key. Returns false for any failure (bad signature format,
 * unparseable key, wrong key) — inbound pairing traffic is untrusted.
 */
export async function verifyPayload(publicKeyJwk, payload, sigB64) {
    try {
        const key = await crypto.subtle.importKey(
            "jwk",
            withoutKeyOps(publicKeyJwk),
            ECDSA_PARAMS,
            false,
            ["verify"],
        );
        return await crypto.subtle.verify(
            { name: "ECDSA", hash: "SHA-256" },
            key,
            b64ToBuf(sigB64),
            pairingCanonicalBytes(payload),
        );
    } catch {
        return false;
    }
}
