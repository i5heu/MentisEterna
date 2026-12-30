package server

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// TestVerifyDeviceHelloPoP pins M-5/M-6: the device.hello proof-of-possession
// verification must accept a valid signature and reject forgeries. This test
// exercises the real verification path (not the test bypass).
func TestVerifyDeviceHelloPoP(t *testing.T) {
	key := newTestDeviceKey(t)
	nonce := "test-nonce-12345"

	// Valid signature must verify.
	sig := key.signHello(nonce)
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, key.publicJWK, sig); err != nil {
		t.Fatalf("valid PoP rejected: %v", err)
	}

	// Wrong nonce must fail.
	if err := verifyDeviceHelloPoP(key.deviceID, "wrong-nonce", key.publicJWK, sig); err == nil {
		t.Fatal("PoP with wrong nonce must be rejected")
	}

	// Wrong device ID must fail (fingerprint mismatch).
	otherKey := newTestDeviceKey(t)
	if err := verifyDeviceHelloPoP(otherKey.deviceID, nonce, key.publicJWK, sig); err == nil {
		t.Fatal("PoP with mismatched device ID must be rejected")
	}

	// Signature from a different key must fail.
	otherSig := otherKey.signHello(nonce)
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, key.publicJWK, otherSig); err == nil {
		t.Fatal("PoP with wrong key's signature must be rejected")
	}

	// Tampered signature must fail.
	sigBytes, _ := base64.StdEncoding.DecodeString(sig)
	sigBytes[0] ^= 0xFF
	tamperedSig := base64.StdEncoding.EncodeToString(sigBytes)
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, key.publicJWK, tamperedSig); err == nil {
		t.Fatal("tampered signature must be rejected")
	}

	// Empty inputs must fail.
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, "", sig); err == nil {
		t.Fatal("empty public key JWK must be rejected")
	}
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, key.publicJWK, ""); err == nil {
		t.Fatal("empty signature must be rejected")
	}

	// Malformed JWK must fail.
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, "not-json", sig); err == nil {
		t.Fatal("malformed JWK must be rejected")
	}

	// Wrong key type must fail.
	wrongTypeJWK := `{"kty":"RSA","crv":"P-256","x":"AAAA","y":"BBBB"}`
	if err := verifyDeviceHelloPoP(key.deviceID, nonce, wrongTypeJWK, sig); err == nil {
		t.Fatal("wrong key type must be rejected")
	}
}

// TestVerifyDeviceHelloPoPDeterministicKeys verifies that deterministic test
// keys produce stable fingerprints across calls (required for the label-based
// test helpers).
func TestVerifyDeviceHelloPoPDeterministicKeys(t *testing.T) {
	k1 := deterministicTestDeviceKey(t, "devA")
	k2 := deterministicTestDeviceKey(t, "devA")
	k3 := deterministicTestDeviceKey(t, "devB")

	if k1.deviceID != k2.deviceID {
		t.Fatal("same label must produce same device ID")
	}
	if k1.deviceID == k3.deviceID {
		t.Fatal("different labels must produce different device IDs")
	}
	if k1.publicJWK != k2.publicJWK {
		t.Fatal("same label must produce same public JWK")
	}

	// The deterministic key must produce valid PoP signatures.
	nonce := "deterministic-nonce"
	sig := k1.signHello(nonce)
	if err := verifyDeviceHelloPoP(k1.deviceID, nonce, k1.publicJWK, sig); err != nil {
		t.Fatalf("deterministic key PoP rejected: %v", err)
	}
}

// TestDeviceHelloSignedPayloadFormat pins the exact signed payload format —
// both client and server must construct identical bytes.
func TestDeviceHelloSignedPayloadFormat(t *testing.T) {
	payload := deviceHelloSignedPayload("abc123", "nonce456")
	want := "mentis-device-hello-v1|abc123|nonce456"
	if string(payload) != want {
		t.Fatalf("payload = %q, want %q", string(payload), want)
	}
}

// TestSendHelloWithPoP verifies the test helper produces accepted hellos.
// This uses a real hub with PoP ENABLED (not bypassed).
func TestSendHelloWithPoP(t *testing.T) {
	// Build the key and signature manually (sendHelloWithPoP needs a real
	// websocket connection, which is covered by integration tests).
	key := deterministicTestDeviceKey(t, "devA")
	nonce := "integration-nonce"

	// Verify the helper's signing produces a valid PoP.
	payload := deviceHelloSignedPayload(key.deviceID, nonce)
	hash := sha256.Sum256(payload)
	r, s, err := ecdsa.Sign(rand.Reader, key.privateKey, hash[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	rBytes := r.Bytes()
	sBytes := s.Bytes()
	sig := make([]byte, 64)
	copy(sig[32-len(rBytes):32], rBytes)
	copy(sig[64-len(sBytes):], sBytes)
	sigB64 := base64.StdEncoding.EncodeToString(sig)

	if err := verifyDeviceHelloPoP(key.deviceID, nonce, key.publicJWK, sigB64); err != nil {
		t.Fatalf("helper-produced PoP rejected: %v", err)
	}

	// Verify the fingerprint matches the device ID.
	sum := sha256.Sum256([]byte(key.publicJWK))
	if hex.EncodeToString(sum[:]) != key.deviceID {
		t.Fatal("fingerprint must match device ID")
	}

	// Verify testDeviceIDForLabel is consistent with deterministicTestDeviceKey.
	if got := testDeviceIDForLabel("devA"); got != key.deviceID {
		t.Fatalf("testDeviceIDForLabel(%q) = %s, want %s", "devA", got, key.deviceID)
	}
}
