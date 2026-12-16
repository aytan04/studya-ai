package auth

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestBcryptHasher(t *testing.T) {
	h := NewBcryptHasher(bcrypt.MinCost)

	hash, err := h.Hash("password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Compare(hash, "password123"); err != nil {
		t.Errorf("right password: %v", err)
	}
	if err := h.Compare(hash, "password124"); err == nil {
		t.Error("wrong password matched")
	}
}

func TestBcryptHasherRefusesPasswordsOver72Bytes(t *testing.T) {
	h := NewBcryptHasher(bcrypt.MinCost)
	longest := strings.Repeat("a", 72)

	hash, err := h.Hash(longest)
	if err != nil {
		t.Fatalf("72 bytes must be allowed: %v", err)
	}
	if _, err := h.Hash(longest + "a"); !errors.Is(err, ErrPasswordTooLong) {
		t.Errorf("Hash(73 bytes) = %v, want ErrPasswordTooLong", err)
	}

	// bcrypt alone accepts extra bytes past the 72nd...
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(longest+"anything")) != nil {
		t.Fatal("bcrypt now rejects long passwords itself; this guard may be unneeded")
	}
	// ...the hasher must not.
	if err := h.Compare(hash, longest+"anything"); err == nil {
		t.Error("the 72-byte password followed by extra bytes matched")
	}
}
