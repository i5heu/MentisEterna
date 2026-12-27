package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/i5heu/MentisEterna/internal/db"
)

// This file drives a COMPLETE, cryptographically valid WebAuthn passkey
// login ceremony against handleWebAuthnLoginFinish — something the existing
// suite cannot do without a browser authenticator. The authenticator is
// emulated with stdlib crypto: an ECDSA P-256 keypair, a hand-encoded COSE
// public key, and a real signature over authData || clientDataHash.

// covauthCOSEKeyEC2 hand-encodes a COSE EC2 public key (CBOR map with
// integer keys): {1:2 (EC2), 3:-7 (ES256), -1:1 (P-256), -2:x, -3:y}.
func covauthCOSEKeyEC2(x, y []byte) []byte {
	if len(x) != 32 || len(y) != 32 {
		panic("P-256 coordinates must be 32 bytes")
	}
	buf := []byte{
		0xA5,       // map(5)
		0x01, 0x02, // 1: 2 (kty = EC2)
		0x03, 0x26, // 3: -7 (alg = ES256)
		0x20, 0x01, // -1: 1 (crv = P-256)
		0x21, 0x58, 0x20, // -2: bytes(32) x
	}
	buf = append(buf, x...)
	buf = append(buf, 0x22, 0x58, 0x20) // -3: bytes(32) y
	buf = append(buf, y...)
	return buf
}

// covauthP256Coords returns the 32-byte big-endian X/Y coordinates, split
// from the uncompressed point encoding (0x04 || X || Y) of PublicKey.Bytes.
// (The raw X/Y big.Int fields are deprecated since Go 1.26.)
func covauthP256Coords(t *testing.T, key *ecdsa.PublicKey) (x, y []byte) {
	t.Helper()
	point, err := key.Bytes()
	if err != nil {
		t.Fatalf("encode public key: %v", err)
	}
	if len(point) != 65 || point[0] != 0x04 {
		t.Fatalf("unexpected P-256 point encoding: %d bytes, prefix %#x", len(point), point[0])
	}
	return point[1:33], point[33:65]
}

// covauthBeginLoginChallenge starts a discoverable login and returns the
// ceremony cookie value plus the challenge string from the response.
func covauthBeginLoginChallenge(t *testing.T, s *Server) (waSession, challenge string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/webauthn/login/begin", nil)
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode login/begin response: %v", err)
	}
	if body.Challenge == "" {
		t.Fatal("login/begin response carries no challenge")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			return c.Value, body.Challenge
		}
	}
	t.Fatal("login/begin must set the ceremony cookie")
	return "", ""
}

// covauthSignedAssertion builds a fully valid assertion for the given
// challenge: correct clientData, authenticator data (rpIdHash + UP|UV flags
// + counter), and a real ECDSA signature over authData || clientDataHash.
func covauthSignedAssertion(t *testing.T, priv *ecdsa.PrivateKey, rawID, userHandle []byte, challenge, rpID, origin string, counter uint32) string {
	t.Helper()
	b64 := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

	clientDataJSON := []byte(fmt.Sprintf(
		`{"type":"webauthn.get","challenge":%q,"origin":%q}`, challenge, origin))

	rpIDHash := sha256.Sum256([]byte(rpID))
	authData := make([]byte, 37)
	copy(authData[:32], rpIDHash[:])
	authData[32] = 0x05 // flags: UserPresent | UserVerified
	binary.BigEndian.PutUint32(authData[33:37], counter)

	clientDataHash := sha256.Sum256(clientDataJSON)
	sigData := append(append([]byte{}, authData...), clientDataHash[:]...)
	digest := sha256.Sum256(sigData)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign assertion: %v", err)
	}

	id := b64(rawID)
	return fmt.Sprintf(`{
		"id": %q,
		"rawId": %q,
		"type": "public-key",
		"response": {
			"clientDataJSON": %q,
			"authenticatorData": %q,
			"signature": %q,
			"userHandle": %q
		}
	}`, id, id, b64(clientDataJSON), b64(authData), b64(sig), b64(userHandle))
}

// TestCovauthWebAuthnLoginFinishFullCeremony runs a complete valid passkey
// login: the server must verify the assertion, update the sign counter,
// issue a session token + auth cookie, and answer 200.
func TestCovauthWebAuthnLoginFinishFullCeremony(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	adminID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get admin id: %v", err)
	}

	// The emulated authenticator: a P-256 keypair whose COSE public key is
	// stored as the admin's credential.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	x, y := covauthP256Coords(t, &priv.PublicKey)
	rawID := []byte("covauth-full-ceremony-cred")
	cred := &webauthn.Credential{
		ID:              rawID,
		PublicKey:       covauthCOSEKeyEC2(x, y),
		AttestationType: "none",
	}
	if err := s.db.InsertWebAuthnCredential(adminID, cred); err != nil {
		t.Fatalf("insert credential: %v", err)
	}

	waSession, challenge := covauthBeginLoginChallenge(t, s)
	body := covauthSignedAssertion(t, priv, rawID, db.Int64ToUserHandle(adminID),
		challenge, "localhost", "http://localhost:8080", 1)

	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("full ceremony: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["token"] == "" || resp["expires_at"] == "" {
		t.Fatalf("response must carry token + expires_at: %v", resp)
	}

	// The issued token is a real, usable session.
	username, err := s.db.ValidateSession(resp["token"])
	if err != nil || username != "admin" {
		t.Fatalf("issued token: username=%q err=%v", username, err)
	}

	// The auth cookie rides along for browser clients.
	var sawAuthCookie bool
	for _, c := range w.Result().Cookies() {
		if c.Name == authCookieName && c.Value == resp["token"] {
			sawAuthCookie = true
		}
	}
	if !sawAuthCookie {
		t.Fatal("login/finish must set the auth cookie")
	}

	// The sign counter was persisted (clone detection baseline).
	var signCount int
	if err := s.db.QueryRow(`SELECT sign_count FROM webauthn_credentials WHERE credential_id = ?`, rawID).Scan(&signCount); err != nil {
		t.Fatalf("load sign count: %v", err)
	}
	if signCount != 1 {
		t.Fatalf("sign_count = %d, want 1", signCount)
	}
}

// TestCovauthWebAuthnLoginFinishWrongChallengeRejected pins that the
// ceremony is actually verified: the same signed assertion with a stale
// challenge must fail with 401 and issue no session.
func TestCovauthWebAuthnLoginFinishWrongChallengeRejected(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	adminID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get admin id: %v", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	x, y := covauthP256Coords(t, &priv.PublicKey)
	rawID := []byte("covauth-stale-challenge-cred")
	cred := &webauthn.Credential{ID: rawID, PublicKey: covauthCOSEKeyEC2(x, y), AttestationType: "none"}
	if err := s.db.InsertWebAuthnCredential(adminID, cred); err != nil {
		t.Fatalf("insert credential: %v", err)
	}

	waSession, _ := covauthBeginLoginChallenge(t, s)
	// Sign with a challenge that is NOT the session's.
	forgedChallenge := base64.RawURLEncoding.EncodeToString([]byte("forged-challenge-value"))
	body := covauthSignedAssertion(t, priv, rawID, db.Int64ToUserHandle(adminID),
		forgedChallenge, "localhost", "http://localhost:8080", 1)

	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("stale challenge: expected 401, got %d: %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == authCookieName && c.Value != "" {
			t.Fatal("rejected login must not set an auth cookie")
		}
	}
}

// TestCovauthWebAuthnLoginFinishWrongOriginRejected pins the origin check:
// a correctly signed assertion from an untrusted origin must fail.
func TestCovauthWebAuthnLoginFinishWrongOriginRejected(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	if err := s.db.SetAdminPassword("testpass"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	adminID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get admin id: %v", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	x, y := covauthP256Coords(t, &priv.PublicKey)
	rawID := []byte("covauth-wrong-origin-cred")
	cred := &webauthn.Credential{ID: rawID, PublicKey: covauthCOSEKeyEC2(x, y), AttestationType: "none"}
	if err := s.db.InsertWebAuthnCredential(adminID, cred); err != nil {
		t.Fatalf("insert credential: %v", err)
	}

	waSession, challenge := covauthBeginLoginChallenge(t, s)
	body := covauthSignedAssertion(t, priv, rawID, db.Int64ToUserHandle(adminID),
		challenge, "localhost", "https://evil.example.com", 1)

	r := httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong origin: expected 401, got %d: %s", w.Code, w.Body.String())
	}
}

// covauthCBORBytesHeader returns the CBOR byte-string header for a payload
// of the given length (definite length, CTAP2-canonical).
func covauthCBORBytesHeader(n int) []byte {
	switch {
	case n < 24:
		return []byte{0x40 | byte(n)}
	case n < 256:
		return []byte{0x58, byte(n)}
	default:
		return []byte{0x59, byte(n >> 8), byte(n)}
	}
}

// covauthCBORText encodes a CBOR text string.
func covauthCBORText(s string) []byte {
	buf := []byte{0x60 | byte(len(s))}
	return append(buf, []byte(s)...)
}

// covauthAttestationObjectNone hand-encodes a "none"-format attestation
// object: CBOR {"fmt":"none","attStmt":{},"authData":<authData>}.
func covauthAttestationObjectNone(authData []byte) []byte {
	buf := []byte{0xA3} // map(3)
	buf = append(buf, covauthCBORText("fmt")...)
	buf = append(buf, covauthCBORText("none")...)
	buf = append(buf, covauthCBORText("attStmt")...)
	buf = append(buf, 0xA0) // empty map
	buf = append(buf, covauthCBORText("authData")...)
	buf = append(buf, covauthCBORBytesHeader(len(authData))...)
	buf = append(buf, authData...)
	return buf
}

// covauthRegistrationAuthData builds authenticator data with attested
// credential data: rpIdHash || flags(UP|UV|AT) || counter || AAGUID ||
// credIDLen || credID || COSE key.
func covauthRegistrationAuthData(rpID string, rawID, coseKey []byte, counter uint32) []byte {
	rpIDHash := sha256.Sum256([]byte(rpID))
	buf := make([]byte, 0, 37+16+2+len(rawID)+len(coseKey))
	buf = append(buf, rpIDHash[:]...)
	buf = append(buf, 0x45) // flags: UserPresent | UserVerified | AttestedCredentialData
	var ctr [4]byte
	binary.BigEndian.PutUint32(ctr[:], counter)
	buf = append(buf, ctr[:]...)
	buf = append(buf, make([]byte, 16)...) // AAGUID (zero)
	var idLen [2]byte
	binary.BigEndian.PutUint16(idLen[:], uint16(len(rawID)))
	buf = append(buf, idLen[:]...)
	buf = append(buf, rawID...)
	buf = append(buf, coseKey...)
	return buf
}

// covauthBeginRegisterChallenge starts a registration ceremony for the
// authenticated user and returns the ceremony cookie + challenge.
func covauthBeginRegisterChallenge(t *testing.T, s *Server, authToken string) (waSession, challenge string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/webauthn/register/begin", nil)
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: authToken})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterBegin(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("register/begin: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode register/begin response: %v", err)
	}
	if body.Challenge == "" {
		t.Fatal("register/begin response carries no challenge")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == webAuthnSessionCookie {
			return c.Value, body.Challenge
		}
	}
	t.Fatal("register/begin must set the ceremony cookie")
	return "", ""
}

// covauthSignedAttestation builds a complete, valid registration response
// (fmt "none") for the given challenge.
func covauthSignedAttestation(t *testing.T, priv *ecdsa.PrivateKey, rawID []byte, challenge, rpID, origin string) string {
	t.Helper()
	b64 := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

	x, y := covauthP256Coords(t, &priv.PublicKey)
	coseKey := covauthCOSEKeyEC2(x, y)
	authData := covauthRegistrationAuthData(rpID, rawID, coseKey, 0)
	attObj := covauthAttestationObjectNone(authData)
	clientDataJSON := []byte(fmt.Sprintf(
		`{"type":"webauthn.create","challenge":%q,"origin":%q}`, challenge, origin))

	id := b64(rawID)
	return fmt.Sprintf(`{
		"id": %q,
		"rawId": %q,
		"type": "public-key",
		"response": {
			"clientDataJSON": %q,
			"attestationObject": %q
		}
	}`, id, id, b64(clientDataJSON), b64(attObj))
}

// TestCovauthWebAuthnRegisterFinishFullCeremony runs a complete valid
// passkey REGISTRATION: the server must verify the attestation, persist the
// credential, and answer 201. The credential must then work for login.
func TestCovauthWebAuthnRegisterFinishFullCeremony(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	token := createTestSession(t, s)
	adminID, err := s.db.GetUserID("admin")
	if err != nil {
		t.Fatalf("get admin id: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	rawID := []byte("covauth-register-ceremony-cred")

	waSession, challenge := covauthBeginRegisterChallenge(t, s, token)
	body := covauthSignedAttestation(t, priv, rawID, challenge, "localhost", "http://localhost:8080")

	r := httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("full registration: expected 201, got %d: %s", w.Code, w.Body.String())
	}

	// The credential was persisted for the admin user.
	creds, err := s.db.GetWebAuthnCredentials(adminID)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if len(creds) != 1 || string(creds[0].ID) != string(rawID) {
		t.Fatalf("stored credentials = %+v", creds)
	}

	// And it actually works: a signed assertion with the same key logs in.
	waLogin, loginChallenge := covauthBeginLoginChallenge(t, s)
	assertion := covauthSignedAssertion(t, priv, rawID, db.Int64ToUserHandle(adminID),
		loginChallenge, "localhost", "http://localhost:8080", 1)
	r = httptest.NewRequest(http.MethodPost, "/webauthn/login/finish", strings.NewReader(assertion))
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waLogin})
	w = httptest.NewRecorder()
	s.handleWebAuthnLoginFinish(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login with registered credential: expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

// TestCovauthWebAuthnRegisterFinishBadChallengeRejected pins that
// registration verify actually checks the challenge: a valid attestation
// carrying a stale challenge must fail with 400 and persist nothing.
func TestCovauthWebAuthnRegisterFinishBadChallengeRejected(t *testing.T) {
	s := newTestServer(t)
	if !s.passkeysEnabled() {
		t.Fatal("default test config must keep passkeys enabled")
	}
	token := createTestSession(t, s)

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	rawID := []byte("covauth-register-bad-challenge")

	waSession, _ := covauthBeginRegisterChallenge(t, s, token)
	forged := base64.RawURLEncoding.EncodeToString([]byte("forged-reg-challenge"))
	body := covauthSignedAttestation(t, priv, rawID, forged, "localhost", "http://localhost:8080")

	r := httptest.NewRequest(http.MethodPost, "/webauthn/register/finish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	r.AddCookie(&http.Cookie{Name: webAuthnSessionCookie, Value: waSession})
	w := httptest.NewRecorder()
	s.handleWebAuthnRegisterFinish(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("stale challenge: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM webauthn_credentials`).Scan(&count); err != nil {
		t.Fatalf("count credentials: %v", err)
	}
	if count != 0 {
		t.Fatalf("rejected registration must not persist a credential, have %d", count)
	}
}
