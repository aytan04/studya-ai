package auth

import (
	"strings"
	"testing"

	"github.com/alexedwards/argon2id"
)

func mustHashPassword(t *testing.T, plain string) string {
	t.Helper()
	hash, err := HashPassword(plain)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestHashPasswordUsesOWASPParams(t *testing.T) {
	hash := mustHashPassword(t, "password123")
	if want := "$argon2id$v=19$m=19456,t=2,p=1$"; !strings.HasPrefix(hash, want) {
		t.Errorf("hash %q does not start with %q", hash, want)
	}
}

// A random salt gives two accounts with the same password different hashes,
// and each hash still matches the password.
func TestHashPasswordUsesARandomSalt(t *testing.T) {
	first, second := mustHashPassword(t, "password123"), mustHashPassword(t, "password123")
	if first == second {
		t.Error("the same password hashed twice gave the same hash")
	}
	for _, hash := range []string{first, second} {
		if ok, err := CheckPassword("password123", hash); !ok || err != nil {
			t.Errorf("CheckPassword(%q) = %v, %v; want true, nil", hash, ok, err)
		}
	}
}

func TestCheckPassword(t *testing.T) {
	// Longer than the 72 bytes bcrypt reads: argon2id must use all of it.
	password := strings.Repeat("a", 100)
	hash := mustHashPassword(t, password)

	tests := []struct {
		name, plain string
		want        bool
	}{
		{"right password", password, true},
		{"wrong password", "password123", false},
		{"first 72 bytes only", password[:72], false},
		{"one byte more", password + "a", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := CheckPassword(tt.plain, hash); got != tt.want || err != nil {
				t.Errorf("CheckPassword = %v, %v; want %v, nil", got, err, tt.want)
			}
		})
	}
}

func TestCheckPasswordRejectsOtherHashes(t *testing.T) {
	bcryptHash := "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
	for _, hash := range []string{"", "not-a-hash", bcryptHash} {
		if ok, err := CheckPassword("password123", hash); ok || err == nil {
			t.Errorf("CheckPassword(%q) = %v, %v; want false and an error", hash, ok, err)
		}
	}
}

// The dummy hash only hides whether an email has an account if checking a
// password against it costs as much as checking against a user's hash.
func TestDummyHashCostsTheSameAsAUserHash(t *testing.T) {
	userParams, _, _, err := argon2id.DecodeHash(mustHashPassword(t, "password123"))
	if err != nil {
		t.Fatal(err)
	}
	dummyParams, _, _, err := argon2id.DecodeHash(dummyHash())
	if err != nil {
		t.Fatal(err)
	}
	if *dummyParams != *userParams {
		t.Errorf("dummy hash params %+v, user hash params %+v", *dummyParams, *userParams)
	}
	if first, later := dummyHash(), dummyHash(); first != later {
		t.Error("dummyHash made a new hash on a later call")
	}
}
