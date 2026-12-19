package auth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
)

func TestToUserResponse(t *testing.T) {
	hash, googleID := "$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$a2V5", "google-1"
	created := time.Date(2026, 3, 1, 16, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

	got := toUserResponse(db.User{ID: 1, Email: "ann@example.com", Name: "Ann", PasswordHash: &hash, CreatedAt: created})
	want := UserResponse{ID: 1, Email: "ann@example.com", Name: "Ann", HasPassword: true, CreatedAt: created.UTC()}
	if got != want || got.CreatedAt.Location() != time.UTC {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if toUserResponse(db.User{GoogleID: &googleID}).HasPassword {
		t.Error("an account without a password hash says it has a password")
	}
}

// Clients without cookies (curl, Swagger, mobile apps) take both tokens from
// the body.
func TestAuthResponseHoldsBothTokens(t *testing.T) {
	body, err := json.Marshal(AuthResponse{Tokens: TokenPair{AccessToken: "the-access-token", RefreshToken: "the-refresh-token"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{`"accessToken":"the-access-token"`, `"refreshToken":"the-refresh-token"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the JSON does not hold %s: %s", want, s)
		}
	}
}
