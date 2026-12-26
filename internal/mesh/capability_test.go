package mesh

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

func testCapabilitySecret() []byte {
	return []byte("0123456789abcdef-test-secret")
}

func forgeCapabilityToken(m *CapabilityManager, claims capabilityClaims) string {
	payload, _ := json.Marshal(claims)
	payloadSegment := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := capabilityTokenPrefix + "." + payloadSegment
	return signingInput + "." + m.sign(signingInput)
}

func TestNewCapabilityManagerValidation(t *testing.T) {
	tests := []struct {
		name      string
		secret    []byte
		ttl       time.Duration
		wantErrIs error
		wantTTL   time.Duration
	}{
		{name: "empty secret", secret: nil, ttl: 0, wantErrIs: ErrInvalidCapabilitySecret},
		{name: "short secret", secret: []byte("short"), ttl: 0, wantErrIs: ErrInvalidCapabilitySecret},
		{name: "fifteen byte secret", secret: []byte("123456789012345"), ttl: 0, wantErrIs: ErrInvalidCapabilitySecret},
		{name: "sixteen byte secret default ttl", secret: []byte("1234567890123456"), ttl: 0, wantTTL: DefaultCapabilityTTL},
		{name: "custom ttl", secret: testCapabilitySecret(), ttl: 5 * time.Minute, wantTTL: 5 * time.Minute},
		{name: "max ttl", secret: testCapabilitySecret(), ttl: MaxCapabilityTTL, wantTTL: MaxCapabilityTTL},
		{name: "negative ttl defaults", secret: testCapabilitySecret(), ttl: -time.Second, wantTTL: DefaultCapabilityTTL},
		{name: "ttl above max", secret: testCapabilitySecret(), ttl: MaxCapabilityTTL + time.Second, wantErrIs: ErrInvalidCapabilityTTL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			manager, err := NewCapabilityManager(tt.secret, tt.ttl)

			// Assert
			if tt.wantErrIs != nil {
				if !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("NewCapabilityManager() error = %v, want errors.Is(%v)", err, tt.wantErrIs)
				}
				if manager != nil {
					t.Fatalf("NewCapabilityManager() returned non-nil manager with error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewCapabilityManager() error = %v", err)
			}
			if manager == nil {
				t.Fatal("NewCapabilityManager() returned nil manager")
			}
			if manager.ttl != tt.wantTTL {
				t.Fatalf("ttl = %s, want %s", manager.ttl, tt.wantTTL)
			}
		})
	}
}

func TestCapabilityManagerSecretIsCopied(t *testing.T) {
	// Arrange
	secret := append([]byte(nil), testCapabilitySecret()...)
	manager, err := NewCapabilityManager(secret, time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	token, _, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	// Act mutate original secret slice
	for i := range secret {
		secret[i] = 'x'
	}

	// Assert previously issued token still verifies
	if workload, _, err := manager.Verify(token, now); err != nil || workload != "worker" {
		t.Fatalf("Verify() = (%q, %v), want (worker, nil)", workload, err)
	}
}

func TestCapabilityManagerIssueAndVerify(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 5*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()

	// Act
	token, expires, err := manager.Issue("api-gateway", now)

	// Assert
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	wantExpires := now.Add(5 * time.Minute)
	if !expires.Equal(wantExpires) {
		t.Fatalf("expires = %s, want %s", expires, wantExpires)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "mbcap" || parts[1] == "" || parts[2] == "" {
		t.Fatalf("token format = %q, want mbcap.<payload>.<signature>", token)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payloadBytes, &raw); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if raw["sub"] != "api-gateway" {
		t.Fatalf("payload sub = %v", raw["sub"])
	}
	if raw["iat"] != float64(now.Unix()) || raw["exp"] != float64(wantExpires.Unix()) {
		t.Fatalf("payload timestamps = iat:%v exp:%v, want %d/%d", raw["iat"], raw["exp"], now.Unix(), wantExpires.Unix())
	}
	if jti, ok := raw["jti"].(string); !ok || jti == "" {
		t.Fatalf("payload jti = %v, want non-empty string", raw["jti"])
	}

	workload, gotExpires, err := manager.Verify(token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if workload != "api-gateway" || !gotExpires.Equal(wantExpires) {
		t.Fatalf("Verify() = (%q, %s), want (api-gateway, %s)", workload, gotExpires, wantExpires)
	}

	p, err := manager.VerifyPrincipal(token, now)
	if err != nil {
		t.Fatalf("VerifyPrincipal() error = %v", err)
	}
	wantPrincipal := principal.Principal{
		Kind:      principal.KindCapability,
		Workload:  "api-gateway",
		ExpiresAt: wantExpires,
	}
	if p != wantPrincipal {
		t.Fatalf("VerifyPrincipal() = %+v, want %+v", p, wantPrincipal)
	}
}

func TestCapabilityManagerIssueUniquenessAndEmptyWorkload(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 0)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()

	// Act
	tokenA, _, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue(A) error = %v", err)
	}
	tokenB, expires, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue(B) error = %v", err)
	}

	// Assert
	if tokenA == tokenB {
		t.Fatal("two tokens issued at the same timestamp were identical")
	}
	if !expires.Equal(now.Add(DefaultCapabilityTTL)) {
		t.Fatalf("default ttl expiry = %s, want %s", expires, now.Add(DefaultCapabilityTTL))
	}
	if _, _, err := manager.Issue("", now); !errors.Is(err, ErrInvalidCapabilityWorkload) {
		t.Fatalf("Issue(empty) error = %v, want ErrInvalidCapabilityWorkload", err)
	}
	if _, _, err := manager.Issue("   ", now); !errors.Is(err, ErrInvalidCapabilityWorkload) {
		t.Fatalf("Issue(blank) error = %v, want ErrInvalidCapabilityWorkload", err)
	}
	if workload, _, err := manager.Verify(tokenB, now); err != nil || workload != "worker" {
		t.Fatalf("Verify(tokenB) = (%q, %v), want (worker, nil)", workload, err)
	}
}

func TestCapabilityManagerExpiry(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 2*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	token, expires, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	// Assert valid just before expiry
	if workload, _, err := manager.Verify(token, expires.Add(-time.Second)); err != nil || workload != "worker" {
		t.Fatalf("Verify(before expiry) = (%q, %v), want (worker, nil)", workload, err)
	}

	// Assert expired exactly at expiry
	_, _, err = manager.Verify(token, expires)
	if !errors.Is(err, ErrExpiredCapabilityToken) {
		t.Fatalf("Verify(at expiry) error = %v, want ErrExpiredCapabilityToken", err)
	}
	if errors.Is(err, ErrInvalidCapabilityToken) {
		t.Fatalf("expired token error should not match ErrInvalidCapabilityToken: %v", err)
	}

	// Assert still expired later
	_, _, err = manager.Verify(token, expires.Add(time.Hour))
	if !errors.Is(err, ErrExpiredCapabilityToken) {
		t.Fatalf("Verify(after expiry) error = %v, want ErrExpiredCapabilityToken", err)
	}
	if _, err := manager.VerifyPrincipal(token, expires); !errors.Is(err, ErrExpiredCapabilityToken) {
		t.Fatalf("VerifyPrincipal(expired) error = %v, want ErrExpiredCapabilityToken", err)
	}
}

func TestCapabilityManagerRejectsTampering(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 5*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	token, _, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	parts := strings.Split(token, ".")

	mutateBase64 := func(segment string) string {
		b := []byte(segment)
		if b[0] == 'A' {
			b[0] = 'B'
		} else {
			b[0] = 'A'
		}
		return string(b)
	}

	otherManager, err := NewCapabilityManager([]byte("another-secret-0123456789"), 5*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager(other) error = %v", err)
	}

	cases := []struct {
		name    string
		token   string
		manager *CapabilityManager
	}{
		{name: "empty token", token: ""},
		{name: "wrong prefix", token: "mbcapx." + parts[1] + "." + parts[2]},
		{name: "missing signature", token: "mbcap." + parts[1] + "."},
		{name: "missing payload", token: "mbcap.." + parts[2]},
		{name: "extra segment", token: token + ".extra"},
		{name: "two segments", token: "mbcap." + parts[1]},
		{name: "leading whitespace", token: " " + token},
		{name: "trailing whitespace", token: token + " "},
		{name: "payload tampered", token: "mbcap." + mutateBase64(parts[1]) + "." + parts[2]},
		{name: "signature tampered", token: "mbcap." + parts[1] + "." + mutateBase64(parts[2])},
		{name: "invalid base64 payload", token: "mbcap.%%%." + manager.sign("mbcap.%%%")},
		{name: "invalid base64 signature", token: "mbcap." + parts[1] + ".%%%"},
		{name: "padded signature", token: "mbcap." + parts[1] + "." + parts[2] + "="},
		{name: "wrong secret", token: token, manager: otherManager},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.manager
			if m == nil {
				m = manager
			}
			_, _, err := m.Verify(tt.token, now)
			if err == nil {
				t.Fatalf("Verify(%q) error = nil, want invalid", tt.name)
			}
			if !errors.Is(err, ErrInvalidCapabilityToken) {
				t.Fatalf("Verify(%q) error = %v, want errors.Is(ErrInvalidCapabilityToken)", tt.name, err)
			}
			if errors.Is(err, ErrExpiredCapabilityToken) {
				t.Fatalf("Verify(%q) error matched ErrExpiredCapabilityToken: %v", tt.name, err)
			}
		})
	}
}

func nonCanonicalLastChar(t *testing.T, segment string) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if segment == "" {
		t.Fatal("empty base64 segment")
	}
	index := strings.IndexByte(alphabet, segment[len(segment)-1])
	if index < 0 || index%4 != 0 || index+1 >= len(alphabet) {
		t.Fatalf("segment %q is not in canonical padded form: last index=%d", segment, index)
	}
	return segment[:len(segment)-1] + string(alphabet[index+1])
}

func flipFirstChar(segment string) string {
	if segment[0] == 'A' {
		return "B" + segment[1:]
	}
	return "A" + segment[1:]
}

func TestCapabilityManagerRejectsNonCanonicalBase64(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 5*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	token, _, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	parts := strings.Split(token, ".")

	// Act non-canonical signature alias decodes to the same bytes with non-strict base64
	nonCanonicalSignature := nonCanonicalLastChar(t, parts[2])
	canonicalSignatureBytes, canonicalErr := base64.RawURLEncoding.DecodeString(parts[2])
	aliasSignatureBytes, aliasErr := base64.RawURLEncoding.DecodeString(nonCanonicalSignature)
	if canonicalErr != nil || aliasErr != nil || !bytes.Equal(canonicalSignatureBytes, aliasSignatureBytes) {
		t.Fatalf("signature alias should decode identically non-strictly: canonical=%v alias=%v", canonicalErr, aliasErr)
	}
	_, _, err = manager.Verify("mbcap."+parts[1]+"."+nonCanonicalSignature, now)

	// Assert
	if !errors.Is(err, ErrInvalidCapabilityToken) {
		t.Fatalf("Verify(non-canonical signature) error = %v, want ErrInvalidCapabilityToken", err)
	}

	// Arrange non-canonical payload with a valid signature over that segment
	claims := capabilityClaims{
		Subject:    "worker",
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(time.Minute).Unix(),
		Capability: "id",
	}
	payloadBytes, marshalErr := json.Marshal(claims)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	for len(payloadBytes)%3 == 0 {
		claims.Subject += "x"
		payloadBytes, marshalErr = json.Marshal(claims)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
	}
	canonicalPayload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	nonCanonicalPayload := nonCanonicalLastChar(t, canonicalPayload)
	canonicalPayloadBytes, canonicalErr := base64.RawURLEncoding.DecodeString(canonicalPayload)
	aliasPayloadBytes, aliasErr := base64.RawURLEncoding.DecodeString(nonCanonicalPayload)
	if canonicalErr != nil || aliasErr != nil || !bytes.Equal(canonicalPayloadBytes, aliasPayloadBytes) {
		t.Fatalf("payload alias should decode identically non-strictly: canonical=%v alias=%v", canonicalErr, aliasErr)
	}
	signingInput := capabilityTokenPrefix + "." + nonCanonicalPayload
	nonCanonicalPayloadToken := signingInput + "." + manager.sign(signingInput)

	// Act
	_, _, err = manager.Verify(nonCanonicalPayloadToken, now)

	// Assert
	if !errors.Is(err, ErrInvalidCapabilityToken) {
		t.Fatalf("Verify(non-canonical payload) error = %v, want ErrInvalidCapabilityToken", err)
	}

	// Act real payload and signature byte tampering
	_, _, payloadTamperErr := manager.Verify("mbcap."+flipFirstChar(parts[1])+"."+parts[2], now)
	_, _, signatureTamperErr := manager.Verify("mbcap."+parts[1]+"."+flipFirstChar(parts[2]), now)

	// Assert
	if !errors.Is(payloadTamperErr, ErrInvalidCapabilityToken) {
		t.Fatalf("Verify(payload tampered) error = %v, want ErrInvalidCapabilityToken", payloadTamperErr)
	}
	if !errors.Is(signatureTamperErr, ErrInvalidCapabilityToken) {
		t.Fatalf("Verify(signature tampered) error = %v, want ErrInvalidCapabilityToken", signatureTamperErr)
	}
}

func TestCapabilityManagerRejectsInvalidSignedClaims(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), 5*time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()

	cases := []struct {
		name      string
		claims    capabilityClaims
		wantErrIs error
	}{
		{
			name:      "missing subject",
			claims:    capabilityClaims{Subject: "", IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Capability: "id"},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "missing jwt id",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Capability: ""},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "zero issued at",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: 0, ExpiresAt: now.Add(time.Minute).Unix(), Capability: "id"},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "expires before issued",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: now.Unix(), ExpiresAt: now.Add(-time.Minute).Unix(), Capability: "id"},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "lifetime above max",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: now.Unix(), ExpiresAt: now.Add(MaxCapabilityTTL + time.Second).Unix(), Capability: "id"},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "issued far in future",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: now.Add(10 * time.Second).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Capability: "id"},
			wantErrIs: ErrInvalidCapabilityToken,
		},
		{
			name:      "expired",
			claims:    capabilityClaims{Subject: "worker", IssuedAt: now.Add(-2 * time.Minute).Unix(), ExpiresAt: now.Add(-time.Minute).Unix(), Capability: "id"},
			wantErrIs: ErrExpiredCapabilityToken,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			token := forgeCapabilityToken(manager, tt.claims)
			_, _, err := manager.Verify(token, now)
			if !errors.Is(err, tt.wantErrIs) {
				t.Fatalf("Verify() error = %v, want errors.Is(%v)", err, tt.wantErrIs)
			}
		})
	}

	// Act signed malformed JSON payload
	payloadSegment := base64.RawURLEncoding.EncodeToString([]byte("not-json"))
	signingInput := capabilityTokenPrefix + "." + payloadSegment
	badToken := signingInput + "." + manager.sign(signingInput)

	// Assert
	if _, _, err := manager.Verify(badToken, now); !errors.Is(err, ErrInvalidCapabilityToken) {
		t.Fatalf("Verify(malformed JSON) error = %v, want ErrInvalidCapabilityToken", err)
	}
}

func TestCapabilityManagerNilReceiver(t *testing.T) {
	var nilManager *CapabilityManager
	if _, _, err := nilManager.Issue("worker", time.Now()); !errors.Is(err, ErrInvalidCapabilitySecret) {
		t.Fatalf("nil Issue() error = %v, want ErrInvalidCapabilitySecret", err)
	}
	if _, _, err := nilManager.Verify("token", time.Now()); !errors.Is(err, ErrInvalidCapabilityToken) {
		t.Fatalf("nil Verify() error = %v, want ErrInvalidCapabilityToken", err)
	}
}

func TestCapabilityManagerConcurrentIssueAndVerify(t *testing.T) {
	// Arrange
	manager, err := NewCapabilityManager(testCapabilitySecret(), time.Minute)
	if err != nil {
		t.Fatalf("NewCapabilityManager() error = %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	sharedToken, _, err := manager.Issue("worker", now)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	var wg sync.WaitGroup
	const goroutines = 8
	const iterations = 50
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				workload := "worker"
				if id%2 == 0 {
					token, _, err := manager.Issue(workload, now)
					if err != nil {
						t.Errorf("Issue() error = %v", err)
						continue
					}
					if got, _, err := manager.Verify(token, now); err != nil || got != workload {
						t.Errorf("Verify(fresh) = (%q, %v), want (%q, nil)", got, err, workload)
					}
					continue
				}
				if got, _, err := manager.Verify(sharedToken, now); err != nil || got != "worker" {
					t.Errorf("Verify(shared) = (%q, %v), want (worker, nil)", got, err)
				}
				if _, _, err := manager.Verify("mbcap.bad.token", now); !errors.Is(err, ErrInvalidCapabilityToken) {
					t.Errorf("Verify(bad) error = %v, want ErrInvalidCapabilityToken", err)
				}
			}
		}(g)
	}
	wg.Wait()
}
