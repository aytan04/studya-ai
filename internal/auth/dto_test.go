package auth

import (
	"encoding/json"
	"strings"
	"testing"
)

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
