package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"testing"
)

// testDeviceKey holds a test ECDSA P-256 key pair for device.hello PoP.
type testDeviceKey struct {
	privateKey *ecdsa.PrivateKey
	publicJWK  string // exact JSON string whose SHA-256 is the device id
	deviceID   string // SHA-256 hex of publicJWK
}

// newTestDeviceKey generates a random ECDSA P-256 key pair and builds the
// JWK + fingerprint. The testing.T parameter is optional (nil is fine).
func newTestDeviceKey(t *testing.T) *testDeviceKey {
	if t != nil {
		t.Helper()
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(fmt.Sprintf("generate ECDSA key: %v", err))
	}
	return testDeviceKeyFromPrivate(t, priv)
}

// deterministicTestDeviceKey derives a stable ECDSA P-256 key pair from a
// string label. The same label always produces the same key pair and thus
// the same device id (fingerprint), so tests can use human-readable labels
// like "devA" and map them to stable fingerprints. The testing.T parameter
// is optional (nil is fine).
func deterministicTestDeviceKey(t *testing.T, label string) *testDeviceKey {
	if t != nil {
		t.Helper()
	}
	hash := sha256.Sum256([]byte("mentis-test-device-key|v1|" + label))
	d := new(big.Int).SetBytes(hash[:])
	n := elliptic.P256().Params().N
	d.Mod(d, n)
	if d.Sign() == 0 {
		d.SetInt64(1)
	}
	priv := new(ecdsa.PrivateKey)
	//nolint:staticcheck // SA1019: construction-time assignment in tests
	priv.PublicKey.Curve = elliptic.P256()
	//nolint:staticcheck // SA1019: construction-time assignment in tests
	priv.D = d
	//nolint:staticcheck // SA1019: construction-time assignment in tests
	priv.PublicKey.X, priv.PublicKey.Y = elliptic.P256().ScalarBaseMult(d.Bytes())
	return testDeviceKeyFromPrivate(t, priv)
}

// testDeviceKeyFromPrivate builds the JWK + fingerprint from a private key.
func testDeviceKeyFromPrivate(t *testing.T, priv *ecdsa.PrivateKey) *testDeviceKey {
	if t != nil {
		t.Helper()
	}
	//nolint:staticcheck // SA1019: reading coordinates for JWK encoding in tests
	xBytes := priv.PublicKey.X.Bytes()
	//nolint:staticcheck // SA1019: reading coordinates for JWK encoding in tests
	yBytes := priv.PublicKey.Y.Bytes()
	xPad := make([]byte, 32)
	yPad := make([]byte, 32)
	copy(xPad[32-len(xBytes):], xBytes)
	copy(yPad[32-len(yBytes):], yBytes)

	jwk := fmt.Sprintf(`{"crv":"P-256","ext":true,"key_ops":["deriveKey"],"kty":"EC","x":"%s","y":"%s"}`,
		base64.RawURLEncoding.EncodeToString(xPad),
		base64.RawURLEncoding.EncodeToString(yPad),
	)
	sum := sha256.Sum256([]byte(jwk))
	return &testDeviceKey{
		privateKey: priv,
		publicJWK:  jwk,
		deviceID:   hex.EncodeToString(sum[:]),
	}
}

// testDeviceIDForLabel returns the stable device id (fingerprint) for a
// human-readable label. Panics on error (fine in tests) so it can be used
// without a *testing.T parameter.
func testDeviceIDForLabel(label string) string {
	key := deterministicTestDeviceKey(nil, label)
	return key.deviceID
}

// signHello produces the base64(r||s) ECDSA signature over the device.hello
// PoP payload, matching the frontend's signDeviceHello.
func (k *testDeviceKey) signHello(nonce string) string {
	payload := deviceHelloSignedPayload(k.deviceID, nonce)
	hash := sha256.Sum256(payload)
	r, s, err := ecdsa.Sign(rand.Reader, k.privateKey, hash[:])
	if err != nil {
		panic(fmt.Sprintf("sign hello: %v", err))
	}
	// WebCrypto produces raw r||s (64 bytes for P-256), not ASN.1 DER.
	rBytes := r.Bytes()
	sBytes := s.Bytes()
	sig := make([]byte, 64)
	copy(sig[32-len(rBytes):32], rBytes)
	copy(sig[64-len(sBytes):], sBytes)
	return base64.StdEncoding.EncodeToString(sig)
}
