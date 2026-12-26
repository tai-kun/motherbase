package mesh

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	// DefaultCapabilityTTL is the default lifetime of issued capability tokens.
	DefaultCapabilityTTL = 15 * time.Minute
	// MaxCapabilityTTL is the maximum accepted lifetime for capability tokens.
	MaxCapabilityTTL = 15 * time.Minute

	capabilityTokenPrefix    = "mbcap"
	minCapabilitySecretBytes = 16
	capabilityNonceBytes     = 16
	capabilityClockSkew      = 5 * time.Second
	capabilityTokenParts     = 3
)

var capabilityEncoding = base64.RawURLEncoding.Strict()

var (
	// ErrInvalidCapabilityToken indicates a malformed or tampered token.
	ErrInvalidCapabilityToken = errors.New("mesh: invalid capability token")
	// ErrExpiredCapabilityToken indicates a structurally valid but expired token.
	ErrExpiredCapabilityToken = errors.New("mesh: expired capability token")
	// ErrInvalidCapabilitySecret indicates a secret shorter than 16 bytes.
	ErrInvalidCapabilitySecret = errors.New("mesh: capability secret must be at least 16 bytes")
	// ErrInvalidCapabilityTTL indicates a TTL above MaxCapabilityTTL.
	ErrInvalidCapabilityTTL = errors.New("mesh: capability ttl is out of range")
	// ErrInvalidCapabilityWorkload indicates an empty workload subject.
	ErrInvalidCapabilityWorkload = errors.New("mesh: capability workload is required")
)

// CapabilityManager issues and verifies short-lived HMAC-SHA256 capability
// tokens. It is immutable and safe for concurrent use.
type CapabilityManager struct {
	secret []byte
	ttl    time.Duration
}

type capabilityClaims struct {
	Subject    string `json:"sub"`
	IssuedAt   int64  `json:"iat"`
	ExpiresAt  int64  `json:"exp"`
	Capability string `json:"jti"`
}

// NewCapabilityManager creates a manager with the given HMAC secret and TTL.
// A zero or negative TTL selects DefaultCapabilityTTL; values larger than
// MaxCapabilityTTL are rejected. Secrets must be at least 16 bytes.
func NewCapabilityManager(secret []byte, ttl time.Duration) (*CapabilityManager, error) {
	if len(secret) < minCapabilitySecretBytes {
		return nil, fmt.Errorf("%w: got %d bytes, need at least %d", ErrInvalidCapabilitySecret, len(secret), minCapabilitySecretBytes)
	}
	if ttl <= 0 {
		ttl = DefaultCapabilityTTL
	}
	if ttl > MaxCapabilityTTL {
		return nil, fmt.Errorf("%w: got %s, must be at most %s", ErrInvalidCapabilityTTL, ttl, MaxCapabilityTTL)
	}
	secretCopy := make([]byte, len(secret))
	copy(secretCopy, secret)
	return &CapabilityManager{secret: secretCopy, ttl: ttl}, nil
}

// Issue creates a signed capability token for workload at now and returns the
// token and its expiration time.
func (m *CapabilityManager) Issue(workload string, now time.Time) (token string, expires time.Time, err error) {
	if m == nil || len(m.secret) < minCapabilitySecretBytes {
		return "", time.Time{}, ErrInvalidCapabilitySecret
	}
	if strings.TrimSpace(workload) == "" {
		return "", time.Time{}, ErrInvalidCapabilityWorkload
	}
	nonce := make([]byte, capabilityNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", time.Time{}, fmt.Errorf("mesh: generate capability nonce: %w", err)
	}
	claims := capabilityClaims{
		Subject:    workload,
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(m.ttl).Unix(),
		Capability: base64.RawURLEncoding.EncodeToString(nonce),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("mesh: encode capability claims: %w", err)
	}
	payloadSegment := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := capabilityTokenPrefix + "." + payloadSegment
	signature := m.sign(signingInput)
	token = signingInput + "." + signature
	return token, time.Unix(claims.ExpiresAt, 0).UTC(), nil
}

// Verify validates token at now and returns its workload subject and expiry.
func (m *CapabilityManager) Verify(token string, now time.Time) (workload string, expires time.Time, err error) {
	if m == nil || len(m.secret) < minCapabilitySecretBytes {
		return "", time.Time{}, fmt.Errorf("%w: manager is not initialized", ErrInvalidCapabilityToken)
	}
	parts := strings.Split(token, ".")
	if len(parts) != capabilityTokenParts || parts[0] != capabilityTokenPrefix || parts[1] == "" || parts[2] == "" {
		return "", time.Time{}, fmt.Errorf("%w: malformed token", ErrInvalidCapabilityToken)
	}
	providedSignature, err := capabilityEncoding.DecodeString(parts[2])
	if err != nil || len(providedSignature) != sha256.Size {
		return "", time.Time{}, fmt.Errorf("%w: malformed signature", ErrInvalidCapabilityToken)
	}
	expectedSignature, err := capabilityEncoding.DecodeString(m.sign(parts[0] + "." + parts[1]))
	if err != nil || !hmac.Equal(providedSignature, expectedSignature) {
		return "", time.Time{}, fmt.Errorf("%w: signature mismatch", ErrInvalidCapabilityToken)
	}
	payload, err := capabilityEncoding.DecodeString(parts[1])
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: malformed payload", ErrInvalidCapabilityToken)
	}
	var claims capabilityClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", time.Time{}, fmt.Errorf("%w: malformed claims", ErrInvalidCapabilityToken)
	}
	if err := validateCapabilityClaims(claims, now); err != nil {
		return "", time.Time{}, err
	}
	return claims.Subject, time.Unix(claims.ExpiresAt, 0).UTC(), nil
}

// VerifyPrincipal validates token and returns a capability principal.
func (m *CapabilityManager) VerifyPrincipal(token string, now time.Time) (principal.Principal, error) {
	workload, expires, err := m.Verify(token, now)
	if err != nil {
		return principal.Principal{}, err
	}
	return principal.Principal{
		Kind:      principal.KindCapability,
		Workload:  workload,
		ExpiresAt: expires,
	}, nil
}

func (m *CapabilityManager) sign(signingInput string) string {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(signingInput))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func validateCapabilityClaims(claims capabilityClaims, now time.Time) error {
	if strings.TrimSpace(claims.Subject) == "" {
		return fmt.Errorf("%w: missing subject", ErrInvalidCapabilityToken)
	}
	if strings.TrimSpace(claims.Capability) == "" {
		return fmt.Errorf("%w: missing capability id", ErrInvalidCapabilityToken)
	}
	if claims.IssuedAt <= 0 || claims.ExpiresAt <= 0 || claims.ExpiresAt <= claims.IssuedAt {
		return fmt.Errorf("%w: invalid token lifetime", ErrInvalidCapabilityToken)
	}
	if claims.ExpiresAt-claims.IssuedAt > int64(MaxCapabilityTTL/time.Second) {
		return fmt.Errorf("%w: token lifetime exceeds maximum", ErrInvalidCapabilityToken)
	}
	nowUnix := now.Unix()
	if claims.IssuedAt > nowUnix+int64(capabilityClockSkew/time.Second) {
		return fmt.Errorf("%w: issued in the future", ErrInvalidCapabilityToken)
	}
	if claims.ExpiresAt <= nowUnix {
		return fmt.Errorf("%w: token expired at %s", ErrExpiredCapabilityToken, time.Unix(claims.ExpiresAt, 0).UTC().Format(time.RFC3339))
	}
	return nil
}
