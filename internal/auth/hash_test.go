package auth

import (
	"strings"
	"testing"
)

func TestHashToken(t *testing.T) {
	m := newTestTokens()
	first, err := m.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := HashToken(first.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if want := "$argon2id$v=19$m=19456,t=2,p=1$"; !strings.HasPrefix(hash, want) {
		t.Errorf("hash %q does not start with %q", hash, want)
	}
	if ok, err := CheckToken(first.RefreshToken, hash); !ok || err != nil {
		t.Errorf("CheckToken(the same token) = %v, %v; want true, nil", ok, err)
	}

	// Every refresh token starts with the same header and first claims, so two
	// of them share the 72 bytes bcrypt would read. argon2id must tell them apart.
	second, _ := m.Issue(42)
	if first.RefreshToken[:72] != second.RefreshToken[:72] {
		t.Fatal("expected the two tokens to share their first 72 bytes")
	}
	if ok, err := CheckToken(second.RefreshToken, hash); ok || err != nil {
		t.Errorf("CheckToken(another token) = %v, %v; want false, nil", ok, err)
	}
}
