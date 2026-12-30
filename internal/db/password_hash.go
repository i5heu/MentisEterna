package db

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	argon2Memory      = 64 * 1024
	argon2Iterations  = 3
	argon2Parallelism = 2
	argon2KeyLength   = 32
	argon2SaltLength  = 16
)

func hashPassword(plaintext string) (string, error) {
	salt, err := randomBytes(argon2SaltLength)
	if err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	hash := argon2.IDKey([]byte(plaintext), salt, argon2Iterations, argon2Memory, argon2Parallelism, argon2KeyLength)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argon2Memory,
		argon2Iterations,
		argon2Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// verifyPasswordHash verifies a plaintext password against a stored argon2id
// hash. Legacy unsalted SHA-512 hashes are no longer accepted (L-5/L-16): they
// are trivially crackable offline, and the in-place upgrade path meant a
// stolen DB remained exploitable until the owner happened to log in. Databases
// still carrying a legacy hash must have the password reset via SetAdminPassword.
func verifyPasswordHash(stored, plaintext string) (bool, error) {
	if isLegacySHA512Hash(stored) {
		return false, fmt.Errorf("legacy SHA-512 password hashes are no longer accepted; reset the admin password")
	}
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, fmt.Errorf("unsupported password hash format")
	}
	if parts[2] != "v=19" {
		return false, fmt.Errorf("unsupported argon2 version %q", parts[2])
	}

	params, err := parseArgon2Params(parts[3])
	if err != nil {
		return false, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("decode argon2 salt: %w", err)
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("decode argon2 hash: %w", err)
	}
	actual := argon2.IDKey([]byte(plaintext), salt, params.iterations, params.memory, params.parallelism, uint32(len(expected)))
	return subtle.ConstantTimeCompare(expected, actual) == 1, nil
}

type argon2Params struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
}

// Upper bounds for argon2 parameters read back from a DB row. The parameters
// are stored beside the hash, so a hostile/restored database could otherwise
// declare m=4 GiB or t=1e6 and OOM/hang the first login (parameters are
// attacker-controlled input at that trust boundary). Legitimate hashes use
// the constants above (64 MiB, t=3, p=2); anything beyond these caps is
// rejected.
const (
	argon2MaxMemoryKiB   = 256 * 1024
	argon2MaxIterations  = 10
	argon2MaxParallelism = 16
)

func parseArgon2Params(raw string) (argon2Params, error) {
	var params argon2Params
	for _, part := range strings.Split(raw, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			return argon2Params{}, fmt.Errorf("invalid argon2 params %q", raw)
		}
		switch kv[0] {
		case "m":
			n, err := strconv.ParseUint(kv[1], 10, 32)
			if err != nil {
				return argon2Params{}, fmt.Errorf("parse argon2 memory: %w", err)
			}
			if n > argon2MaxMemoryKiB {
				return argon2Params{}, fmt.Errorf("argon2 memory %d KiB exceeds the %d KiB safety cap", n, argon2MaxMemoryKiB)
			}
			params.memory = uint32(n)
		case "t":
			n, err := strconv.ParseUint(kv[1], 10, 32)
			if err != nil {
				return argon2Params{}, fmt.Errorf("parse argon2 iterations: %w", err)
			}
			if n > argon2MaxIterations {
				return argon2Params{}, fmt.Errorf("argon2 iterations %d exceeds the %d safety cap", n, argon2MaxIterations)
			}
			params.iterations = uint32(n)
		case "p":
			n, err := strconv.ParseUint(kv[1], 10, 8)
			if err != nil {
				return argon2Params{}, fmt.Errorf("parse argon2 parallelism: %w", err)
			}
			if n > argon2MaxParallelism {
				return argon2Params{}, fmt.Errorf("argon2 parallelism %d exceeds the %d safety cap", n, argon2MaxParallelism)
			}
			params.parallelism = uint8(n)
		}
	}
	if params.memory == 0 || params.iterations == 0 || params.parallelism == 0 {
		return argon2Params{}, fmt.Errorf("invalid argon2 params %q", raw)
	}
	return params, nil
}

func isLegacySHA512Hash(stored string) bool {
	if len(stored) != 128 {
		return false
	}
	for _, c := range stored {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// dummyPasswordHash is a valid argon2id hash of an unknown placeholder,
// computed once per process. CheckPassword verifies a plaintext against it
// when the username does not exist, so the no-such-user path performs the
// same KDF work as a real verification — otherwise response latency
// enumerates valid usernames (measured ~17 µs unknown vs ~61 ms existing).
var (
	dummyHashOnce sync.Once
	dummyHash     string
)

func dummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		h, err := hashPassword("mentis-dummy-placeholder-not-a-credential-7f3a9c21")
		if err == nil {
			dummyHash = h
		}
	})
	return dummyHash
}

func randomBytes(size int) ([]byte, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}
