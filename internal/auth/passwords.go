package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

const (
	argonTime        = 3
	argonMemory      = 64 * 1024
	argonThreads     = 2
	argonSaltLen     = 16
	argonKeyLen      = 32
	minPassword      = 8
	maxPasswordBytes = 256
)

// ErrInvalidPassword indicates a password does not meet policy or a hash is
// malformed.
var ErrInvalidPassword = errors.New("auth: invalid password")

// HashPassword hashes password with argon2id in PHC string format. Passwords
// shorter than 8 characters or longer than 256 bytes are rejected.
func HashPassword(password string) (string, error) {
	if len(password) < minPassword {
		return "", fmt.Errorf("%w: password must be at least %d characters", ErrInvalidPassword, minPassword)
	}
	if len(password) > maxPasswordBytes {
		return "", fmt.Errorf("%w: password must be at most %d bytes", ErrInvalidPassword, maxPasswordBytes)
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate password salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemory,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword verifies password against an argon2id PHC hash in constant
// time. A malformed encoded hash or an oversized password returns an error.
func VerifyPassword(password, encoded string) (bool, error) {
	if len(password) > maxPasswordBytes {
		return false, fmt.Errorf("%w: password must be at most %d bytes", ErrInvalidPassword, maxPasswordBytes)
	}
	params, salt, expected, err := parsePasswordHash(encoded)
	if err != nil {
		return false, err
	}
	//nolint:gosec // parsed key length is bounded by parsePasswordHash
	actual := argon2.IDKey([]byte(password), salt, params.time, params.memory, params.threads, uint32(len(expected)))
	if subtle.ConstantTimeCompare(actual, expected) != 1 {
		return false, nil
	}
	return true, nil
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

func parsePasswordHash(encoded string) (info argonParams, saltBytes, keyBytes []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argonParams{}, nil, nil, fmt.Errorf("%w: malformed hash", ErrInvalidPassword)
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return argonParams{}, nil, nil, fmt.Errorf("%w: unsupported argon2 version", ErrInvalidPassword)
	}
	var params argonParams
	for _, field := range strings.Split(parts[3], ",") {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			return argonParams{}, nil, nil, fmt.Errorf("%w: malformed hash params", ErrInvalidPassword)
		}
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil || n == 0 {
			return argonParams{}, nil, nil, fmt.Errorf("%w: malformed hash params", ErrInvalidPassword)
		}
		switch key {
		case "m":
			if n > 1024*1024 {
				return argonParams{}, nil, nil, fmt.Errorf("%w: hash memory too large", ErrInvalidPassword)
			}
			params.memory = uint32(n)
		case "t":
			if n > 100 {
				return argonParams{}, nil, nil, fmt.Errorf("%w: hash iterations too large", ErrInvalidPassword)
			}
			params.time = uint32(n)
		case "p":
			if n > 64 {
				return argonParams{}, nil, nil, fmt.Errorf("%w: hash parallelism too large", ErrInvalidPassword)
			}
			params.threads = uint8(n)
		default:
			return argonParams{}, nil, nil, fmt.Errorf("%w: unknown hash param", ErrInvalidPassword)
		}
	}
	if params.memory == 0 || params.time == 0 || params.threads == 0 {
		return argonParams{}, nil, nil, fmt.Errorf("%w: missing hash params", ErrInvalidPassword)
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return argonParams{}, nil, nil, fmt.Errorf("%w: malformed hash salt", ErrInvalidPassword)
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 128 {
		return argonParams{}, nil, nil, fmt.Errorf("%w: malformed hash key", ErrInvalidPassword)
	}
	return params, salt, key, nil
}

var (
	dummyHashOnce sync.Once
	dummyHash     string
)

func dummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		dummyHash, _ = HashPassword("motherbase-dummy-password")
	})
	return dummyHash
}

func verifyDummyPassword(password string) {
	_, _ = VerifyPassword(password, dummyPasswordHash())
}
