package auth_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/tai-kun/motherbase/internal/auth"
)

func TestHashAndVerifyPassword(t *testing.T) {
	// Arrange
	password := "correct-horse-battery"

	// Act
	first, err := auth.HashPassword(password)

	// Assert
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}
	if !strings.HasPrefix(first, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("hash = %q, unexpected PHC prefix", first)
	}
	if strings.Contains(first, password) {
		t.Error("hash contains plaintext password")
	}
	parts := strings.Split(first, "$")
	if len(parts) != 6 {
		t.Fatalf("PHC parts = %d, want 6", len(parts))
	}
	ok, err := auth.VerifyPassword(password, first)
	if err != nil || !ok {
		t.Errorf("VerifyPassword(correct) = %v, %v, want true, nil", ok, err)
	}
	ok, err = auth.VerifyPassword("wrong-password", first)
	if err != nil || ok {
		t.Errorf("VerifyPassword(wrong) = %v, %v, want false, nil", ok, err)
	}
	second, err := auth.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() second error = %v", err)
	}
	if first == second {
		t.Error("password hashes should use unique salts")
	}
}

func TestHashPasswordMinimumLength(t *testing.T) {
	for _, password := range []string{"", "short", "7chars!"} {
		_, err := auth.HashPassword(password)
		if !errors.Is(err, auth.ErrInvalidPassword) {
			t.Errorf("HashPassword(%q) error = %v, want ErrInvalidPassword", password, err)
		}
	}
	if _, err := auth.HashPassword("8chars!!"); err != nil {
		t.Errorf("HashPassword(8 chars) error = %v", err)
	}
}

func TestVerifyPasswordMalformedHash(t *testing.T) {
	badHashes := []string{
		"",
		"plaintext",
		"$argon2i$v=19$m=65536,t=3,p=2$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNo",
		"$argon2id$v=18$m=65536,t=3,p=2$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNo",
		"$argon2id$v=19$m=bad,t=3,p=2$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNo",
		"$argon2id$v=19$m=65536,t=3,p=2$!!!$aGFzaGhhc2hoYXNo",
		"$argon2id$v=19$m=65536,t=3,p=2$c2FsdHNhbHRzYWx0$!!!",
		"$argon2id$v=19$m=999999999,t=3,p=2$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNo",
	}
	for _, encoded := range badHashes {
		ok, err := auth.VerifyPassword("password", encoded)
		if err == nil || ok {
			t.Errorf("VerifyPassword(malformed %q) = %v, %v, want false,error", encoded, ok, err)
		}
		if !errors.Is(err, auth.ErrInvalidPassword) {
			t.Errorf("error = %v, want ErrInvalidPassword", err)
		}
	}
}
