package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestTokenRoundTrip(t *testing.T) {
	m := newTestTokens()

	access, err := m.NewAccessToken(42)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := m.ParseAccessToken(access); err != nil || id != 42 {
		t.Errorf("ParseAccessToken = %d, %v; want 42", id, err)
	}

	refresh, err := m.NewRefreshToken(42)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := m.ParseRefreshToken(refresh); err != nil || id != 42 {
		t.Errorf("ParseRefreshToken = %d, %v; want 42", id, err)
	}

	if again, _ := m.NewRefreshToken(42); again == refresh {
		t.Error("two refresh tokens for the same user are equal")
	}
}

func TestParseAccessTokenRejects(t *testing.T) {
	m := newTestTokens()
	sign := func(method jwt.SigningMethod, key any, claims jwt.RegisteredClaims) string {
		token, err := jwt.NewWithClaims(method, claims).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	valid := jwt.RegisteredClaims{Subject: "42", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}
	expired, noExpiry, badSubject := valid, valid, valid
	expired.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	noExpiry.ExpiresAt = nil
	badSubject.Subject = "ann"
	refresh, _ := m.NewRefreshToken(42)

	tests := map[string]string{
		"not a JWT":          "not-a-jwt",
		"refresh token":      refresh,
		"other secret":       sign(jwt.SigningMethodHS256, []byte("some-other-secret-of-32-characters"), valid),
		"HS512, same secret": sign(jwt.SigningMethodHS512, m.accessSecret, valid),
		"alg none":           sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid),
		"expired":            sign(jwt.SigningMethodHS256, m.accessSecret, expired),
		"no expiry":          sign(jwt.SigningMethodHS256, m.accessSecret, noExpiry),
		"subject not an id":  sign(jwt.SigningMethodHS256, m.accessSecret, badSubject),
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			if id, err := m.ParseAccessToken(token); err == nil {
				t.Errorf("accepted, for user %d", id)
			}
		})
	}
}
