// E2E crypto primitives — node jest environment (no DOM/localStorage, so
// store.js and pairing.js are intentionally not imported here).

import {
    b64ToBuf,
    bufToB64,
    canonicalJwkString,
    decryptJSON,
    deriveSessionKey,
    encryptJSON,
    fingerprint,
    generateDeviceKeyPair,
    signDeviceHello,
    signPayload,
    verifyPayload,
} from "../crypto.js";

describe("device ECDH + AES-GCM primitives", () => {
    test("key symmetry: both sides of a pairing derive the same session key", async () => {
        const a = await generateDeviceKeyPair();
        const b = await generateDeviceKeyPair();

        const aSide = await deriveSessionKey(a.privateKeyJwk, b.publicKeyJwk);
        const bSide = await deriveSessionKey(b.privateKeyJwk, a.publicKeyJwk);

        const secret = { hello: "device b", n: 42, nested: { ok: true } };
        const ciphertext = await encryptJSON(aSide, secret);
        // B-side key decrypts A-side ciphertext and vice versa.
        expect(await decryptJSON(bSide, ciphertext)).toEqual(secret);

        const ciphertext2 = await encryptJSON(bSide, { back: "at you" });
        expect(await decryptJSON(aSide, ciphertext2)).toEqual({ back: "at you" });
    });

    test("encryptJSON/decryptJSON round-trip", async () => {
        const a = await generateDeviceKeyPair();
        const b = await generateDeviceKeyPair();
        const key = await deriveSessionKey(a.privateKeyJwk, b.publicKeyJwk);

        const obj = { text: "héllo wörld — ünïcode ✓", list: [1, 2, 3] };
        const payload = await encryptJSON(key, obj);
        expect(typeof payload).toBe("string");
        expect(await decryptJSON(key, payload)).toEqual(obj);
    });

    test("tampered ciphertext is rejected", async () => {
        const a = await generateDeviceKeyPair();
        const b = await generateDeviceKeyPair();
        const key = await deriveSessionKey(a.privateKeyJwk, b.publicKeyJwk);

        const payload = await encryptJSON(key, { secret: "do not read" });
        const bytes = b64ToBuf(payload);
        bytes[bytes.length - 1] ^= 0xff; // flip one byte in the ciphertext
        await expect(decryptJSON(key, bufToB64(bytes))).rejects.toThrow();
    });

    test("fingerprint is stable per key and differs across keypairs", async () => {
        const a = await generateDeviceKeyPair();
        const b = await generateDeviceKeyPair();

        const a1 = await fingerprint(a.publicKeyJwk);
        const a2 = await fingerprint(a.publicKeyJwk);
        const b1 = await fingerprint(b.publicKeyJwk);

        expect(a1).toBe(a2);
        expect(a1).toMatch(/^[0-9a-f]{64}$/);
        expect(a1).not.toBe(b1);
    });

    test("fingerprint is canonical over key bytes: aliased JWK serializations of the same key agree", async () => {
        const a = await generateDeviceKeyPair();

        // Same key material, different serializations: reordered members
        // plus extra members (ext/key_ops/alg), and a stripped-down form.
        // Only the RFC 7638 required members {crv,kty,x,y} are hashed.
        const aliased = {
            y: a.publicKeyJwk.y,
            x: a.publicKeyJwk.x,
            kty: a.publicKeyJwk.kty,
            crv: a.publicKeyJwk.crv,
            ext: false,
            key_ops: ["verify"],
            alg: "ECDSA",
        };
        const minimal = {
            crv: a.publicKeyJwk.crv,
            kty: a.publicKeyJwk.kty,
            x: a.publicKeyJwk.x,
            y: a.publicKeyJwk.y,
        };

        const base = await fingerprint(a.publicKeyJwk);
        expect(await fingerprint(aliased)).toBe(base);
        expect(await fingerprint(minimal)).toBe(base);

        // A DIFFERENT key still differs.
        const b = await generateDeviceKeyPair();
        expect(await fingerprint(b.publicKeyJwk)).not.toBe(base);
    });

    test("canonicalJwkString is the exact RFC 7638 form (sorted members, required only, no whitespace)", async () => {
        const a = await generateDeviceKeyPair();
        expect(canonicalJwkString(a.publicKeyJwk)).toBe(
            `{"crv":"P-256","kty":"EC","x":"${a.publicKeyJwk.x}","y":"${a.publicKeyJwk.y}"}`,
        );
        // Extra members of the source JWK do not leak into the canonical form.
        expect(canonicalJwkString(a.publicKeyJwk)).not.toContain("key_ops");
    });

    test("signDeviceHello sends the canonical JWK string whose SHA-256 is the device id", async () => {
        const a = await generateDeviceKeyPair();
        const id = await fingerprint(a.publicKeyJwk);
        const pop = await signDeviceHello(a.privateKeyJwk, a.publicKeyJwk, id, "nonce-1");

        // The server hashes the exact public_key_jwk bytes it receives and
        // compares the hex digest to the claimed device id — these must be
        // the same bytes fingerprint() hashes.
        expect(pop.publicKeyJwk).toBe(canonicalJwkString(a.publicKeyJwk));
        const digest = await crypto.subtle.digest(
            "SHA-256",
            new TextEncoder().encode(pop.publicKeyJwk),
        );
        const hex = [...new Uint8Array(digest)]
            .map((b) => b.toString(16).padStart(2, "0"))
            .join("");
        expect(hex).toBe(id);

        // The signature verifies against the public key over the exact
        // payload string the server rebuilds.
        const key = await crypto.subtle.importKey(
            "jwk",
            {
                kty: a.publicKeyJwk.kty,
                crv: a.publicKeyJwk.crv,
                x: a.publicKeyJwk.x,
                y: a.publicKeyJwk.y,
            },
            { name: "ECDSA", namedCurve: "P-256" },
            false,
            ["verify"],
        );
        const ok = await crypto.subtle.verify(
            { name: "ECDSA", hash: "SHA-256" },
            key,
            b64ToBuf(pop.signature),
            new TextEncoder().encode(`mentis-device-hello-v1|${id}|nonce-1`),
        );
        expect(ok).toBe(true);
    });

    test("signPayload/verifyPayload round-trip: only the owning key verifies", async () => {
        const a = await generateDeviceKeyPair();
        const b = await generateDeviceKeyPair();

        const request = {
            kind: "pair.request",
            v: 1,
            request_id: "req-1",
            name: "Dev A",
            id: await fingerprint(a.publicKeyJwk),
            pub: a.publicKeyJwk,
        };
        const sig = await signPayload(a.privateKeyJwk, request);

        expect(typeof sig).toBe("string");
        expect(await verifyPayload(a.publicKeyJwk, request, sig)).toBe(true);
        // A different device's public key must not verify A's signature.
        expect(await verifyPayload(b.publicKeyJwk, request, sig)).toBe(false);
    });

    test("tampered pairing payload fails verification", async () => {
        const a = await generateDeviceKeyPair();

        const request = {
            kind: "pair.request",
            v: 1,
            request_id: "req-2",
            name: "Dev A",
            id: await fingerprint(a.publicKeyJwk),
            pub: a.publicKeyJwk,
        };
        const sig = await signPayload(a.privateKeyJwk, request);

        // Tampered name, extra fields, and garbage signatures all fail —
        // extra fields are excluded from the canonical bytes, so only the
        // signed identity fields matter.
        expect(
            await verifyPayload(a.publicKeyJwk, { ...request, name: "Evil" }, sig),
        ).toBe(false);
        expect(
            await verifyPayload(a.publicKeyJwk, request, "AAAA"),
        ).toBe(false);
        // Security (L-7): kind, request_id and accepted ARE part of the
        // signed identity — a captured request signature must not replay as
        // a forged response (cross-ceremony replay).
        expect(
            await verifyPayload(
                a.publicKeyJwk,
                { ...request, kind: "pair.response" },
                sig,
            ),
        ).toBe(false);
        expect(
            await verifyPayload(
                a.publicKeyJwk,
                { ...request, request_id: "another-ceremony" },
                sig,
            ),
        ).toBe(false);
        expect(
            await verifyPayload(
                a.publicKeyJwk,
                { ...request, kind: "pair.response", accepted: true },
                sig,
            ),
        ).toBe(false);
    });
});
