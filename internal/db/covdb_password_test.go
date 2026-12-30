package db

import (
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestCovDBHashPasswordFormatAndUniqueness(t *testing.T) {
	h1, err := hashPassword("secret")
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if !strings.HasPrefix(h1, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("unexpected hash format: %q", h1)
	}
	// Random salt: hashing the same plaintext twice differs.
	h2, err := hashPassword("secret")
	if err != nil {
		t.Fatalf("hashPassword 2: %v", err)
	}
	if h1 == h2 {
		t.Error("expected distinct salts for identical plaintexts")
	}

	ok, err := verifyPasswordHash(h1, "secret")
	if err != nil || !ok {
		t.Errorf("verifyPasswordHash(correct) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = verifyPasswordHash(h1, "wrong")
	if err != nil || ok {
		t.Errorf("verifyPasswordHash(wrong) = (%v, %v), want (false, nil)", ok, err)
	}
}

// covdbCraftArgon2Hash builds a valid argon2id hash string with small
// (fast) parameters for exercising verifyPasswordHash directly.
func covdbCraftArgon2Hash(t *testing.T, plaintext string, memory, iterations uint32, parallelism uint8) string {
	t.Helper()
	salt := []byte("0123456789abcdef")
	sum := argon2.IDKey([]byte(plaintext), salt, iterations, memory, parallelism, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		memory, iterations, parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum),
	)
}

func TestCovDBVerifyPasswordHashCustomParams(t *testing.T) {
	stored := covdbCraftArgon2Hash(t, "pw", 8, 1, 1)

	ok, err := verifyPasswordHash(stored, "pw")
	if err != nil || !ok {
		t.Errorf("verify = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = verifyPasswordHash(stored, "nope")
	if err != nil || ok {
		t.Errorf("verify wrong = (%v, %v), want (false, nil)", ok, err)
	}

	// Tampering with the encoded hash must fail verification, not error.
	parts := strings.Split(stored, "$")
	raw, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw[0] ^= 0xFF
	parts[5] = base64.RawStdEncoding.EncodeToString(raw)
	ok, err = verifyPasswordHash(strings.Join(parts, "$"), "pw")
	if err != nil {
		t.Fatalf("verify tampered: %v", err)
	}
	if ok {
		t.Error("tampered hash verified as correct")
	}
}

func TestCovDBVerifyPasswordHashMalformed(t *testing.T) {
	valid := covdbCraftArgon2Hash(t, "pw", 8, 1, 1)
	parts := strings.Split(valid, "$")

	cases := []struct {
		name   string
		stored string
	}{
		{"empty", ""},
		{"no separators", "garbage"},
		{"too few parts", strings.Join(parts[:5], "$")},
		{"too many parts", valid + "$extra"},
		{"wrong algorithm", "$argon2i$v=19$m=8,t=1,p=1$AAAA$BBBB"},
		{"wrong version", "$argon2id$v=16$m=8,t=1,p=1$AAAA$BBBB"},
		{"unparseable memory", "$argon2id$v=19$m=abc,t=1,p=1$AAAA$BBBB"},
		{"unparseable iterations", "$argon2id$v=19$m=8,t=x,p=1$AAAA$BBBB"},
		{"unparseable parallelism", "$argon2id$v=19$m=8,t=1,p=zz$AAAA$BBBB"},
		{"missing parallelism", "$argon2id$v=19$m=8,t=1$AAAA$BBBB"},
		{"param without value", "$argon2id$v=19$m,t=1,p=1$AAAA$BBBB"},
		{"bad salt base64", "$argon2id$v=19$m=8,t=1,p=1$!!!$BBBB"},
		{"bad hash base64", "$argon2id$v=19$m=8,t=1,p=1$AAAA$!!!"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := verifyPasswordHash(tc.stored, "pw")
			if err == nil {
				t.Errorf("expected error for %q", tc.stored)
			}
			if ok {
				t.Errorf("ok=%v, want false on error", ok)
			}
		})
	}
}

// TestCovDBVerifyPasswordHashLegacyRejected pins L-5/L-16: legacy unsalted
// SHA-512 hashes are no longer accepted — they are trivially crackable
// offline, and the previous in-place-upgrade path meant a stolen DB remained
// exploitable until the owner happened to log in.
func TestCovDBVerifyPasswordHashLegacyRejected(t *testing.T) {
	stored := fmt.Sprintf("%x", sha512.Sum512([]byte("legacy-pw")))

	ok, err := verifyPasswordHash(stored, "legacy-pw")
	if err == nil {
		t.Error("legacy SHA-512 hash must be rejected with an error")
	}
	if ok {
		t.Error("legacy SHA-512 hash must not verify, even with the correct password")
	}

	ok, err = verifyPasswordHash(stored, "other")
	if err == nil {
		t.Error("legacy SHA-512 hash must be rejected with an error (wrong password)")
	}
	if ok {
		t.Error("legacy SHA-512 hash must not verify with wrong password")
	}
}

func TestCovDBParseArgon2Params(t *testing.T) {
	valid := []struct {
		raw         string
		memory      uint32
		iterations  uint32
		parallelism uint8
	}{
		{"m=65536,t=3,p=2", 65536, 3, 2},
		{" m=8 , t=1 , p=1 ", 8, 1, 1}, // surrounding whitespace tolerated
		{"m=8,t=1,p=1,x=9", 8, 1, 1},   // unknown keys ignored
		{"p=4,t=2,m=16", 16, 2, 4},     // order-independent
	}
	for _, tc := range valid {
		params, err := parseArgon2Params(tc.raw)
		if err != nil {
			t.Errorf("parseArgon2Params(%q): %v", tc.raw, err)
			continue
		}
		if params.memory != tc.memory || params.iterations != tc.iterations || params.parallelism != tc.parallelism {
			t.Errorf("parseArgon2Params(%q) = %+v, want m=%d t=%d p=%d",
				tc.raw, params, tc.memory, tc.iterations, tc.parallelism)
		}
	}

	invalid := []string{
		"",                               // no key=value pairs
		"m=8,t=1",                        // parallelism missing -> 0
		"m=8,p=1",                        // iterations missing -> 0
		"t=1,p=1",                        // memory missing -> 0
		"m=0,t=1,p=1",                    // zero memory
		"m=8,t=0,p=1",                    // zero iterations
		"m=8,t=1,p=0",                    // zero parallelism
		"m=abc,t=1,p=1",                  // non-numeric memory
		"m=8,t=1,p=256",                  // parallelism overflows uint8
		"m=99999999999999999999,t=1,p=1", // memory overflows uint32
		"m8,t=1,p=1",                     // missing '='
		"m=8,t=1,p=1,",                   // trailing empty part
		"m=8,,p=1",                       // empty middle part
	}
	for _, raw := range invalid {
		if _, err := parseArgon2Params(raw); err == nil {
			t.Errorf("expected error for %q", raw)
		}
	}
}

func TestCovDBIsLegacySHA512Hash(t *testing.T) {
	cases := []struct {
		stored string
		want   bool
	}{
		{strings.Repeat("a", 128), true},
		{strings.Repeat("0", 128), true},
		{strings.Repeat("f", 128), true},
		{strings.Repeat("0123456789abcdef", 8), true},
		{strings.Repeat("g", 128), false},       // non-hex char
		{strings.Repeat("A", 128), false},       // uppercase not accepted
		{strings.Repeat("a", 127), false},       // too short
		{strings.Repeat("a", 129), false},       // too long
		{"", false},                             // empty
		{strings.Repeat("a", 127) + "$", false}, // separator char
	}
	for _, tc := range cases {
		if got := isLegacySHA512Hash(tc.stored); got != tc.want {
			t.Errorf("isLegacySHA512Hash(%.20q...) = %v, want %v", tc.stored, got, tc.want)
		}
	}
}

func TestCovDBRandomBytes(t *testing.T) {
	b1, err := randomBytes(16)
	if err != nil {
		t.Fatalf("randomBytes: %v", err)
	}
	if len(b1) != 16 {
		t.Fatalf("randomBytes(16) returned %d bytes", len(b1))
	}
	b2, err := randomBytes(16)
	if err != nil {
		t.Fatalf("randomBytes 2: %v", err)
	}
	if string(b1) == string(b2) {
		t.Error("two random byte slices are identical")
	}

	// Boundary: size zero is legal and returns an empty slice.
	empty, err := randomBytes(0)
	if err != nil {
		t.Fatalf("randomBytes(0): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("randomBytes(0) returned %d bytes", len(empty))
	}
}
