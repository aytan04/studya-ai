package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestIssue(t *testing.T) {
	m := newTestTokens()
	now := time.Date(2026, 3, 1, 16, 0, 0, 500_000_000, time.FixedZone("UTC+4", 4*60*60))
	m.now = func() time.Time { return now }

	pair, err := m.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	// "exp" holds whole seconds, and the pair must say what the tokens say.
	issuedAt := now.Truncate(time.Second)
	tests := []struct {
		typ       TokenType
		token     string
		secret    []byte
		expiresAt time.Time
		want      time.Time
	}{
		{TokenAccess, pair.AccessToken, m.accessSecret, pair.AccessExpiresAt, issuedAt.Add(15 * time.Minute)},
		{TokenRefresh, pair.RefreshToken, m.refreshSecret, pair.RefreshExpiresAt, issuedAt.Add(time.Hour)},
	}
	for _, tt := range tests {
		t.Run(string(tt.typ), func(t *testing.T) {
			if !tt.expiresAt.Equal(tt.want) || tt.expiresAt.Location() != time.UTC {
				t.Errorf("pair says it expires at %v, want %v in UTC", tt.expiresAt, tt.want)
			}
			keyFunc := func(*jwt.Token) (any, error) { return tt.secret, nil }
			if _, err := jwt.Parse(tt.token, keyFunc, jwt.WithoutClaimsValidation()); err != nil {
				t.Errorf("not signed with the %s secret: %v", tt.typ, err)
			}
			c, err := m.Parse(tt.token, tt.typ)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if id, err := UserIDFromClaims(c); id != 42 || err != nil {
				t.Errorf("UserIDFromClaims = %d, %v; want 42, nil", id, err)
			}
			if c.Type != tt.typ || c.Issuer != "studya" {
				t.Errorf("got type %q, issuer %q", c.Type, c.Issuer)
			}
			if !c.IssuedAt.Equal(issuedAt) || !c.ExpiresAt.Equal(tt.want) {
				t.Errorf("got iat %v, exp %v; want %v, %v", c.IssuedAt, c.ExpiresAt, issuedAt, tt.want)
			}
			if err := uuid.Validate(c.ID); err != nil {
				t.Errorf("jti %q is not a UUID: %v", c.ID, err)
			}
		})
	}
}

// Every token gets its own jti, so no two tokens are equal: not the two of a
// pair, and not two pairs for the same user in the same second.
func TestIssueGivesEveryTokenItsOwnID(t *testing.T) {
	m := newTestTokens()
	now := time.Now()
	m.now = func() time.Time { return now }

	ids := map[string]bool{}
	for range 2 {
		pair, err := m.Issue(42)
		if err != nil {
			t.Fatal(err)
		}
		access, err := m.Parse(pair.AccessToken, TokenAccess)
		if err != nil {
			t.Fatal(err)
		}
		refresh, err := m.Parse(pair.RefreshToken, TokenRefresh)
		if err != nil {
			t.Fatal(err)
		}
		if access.ID == refresh.ID {
			t.Errorf("the access and refresh token share the jti %q", access.ID)
		}
		ids[access.ID], ids[refresh.ID] = true, true
	}
	if len(ids) != 4 {
		t.Errorf("4 tokens have %d different jti values", len(ids))
	}
}

// An access token cannot buy a new pair, and a refresh token cannot call the
// API. The two secrets already see to that; with one secret for both, the
// type claim still does.
func TestParseRefusesTheOtherType(t *testing.T) {
	sameSecret := newTestTokens()
	sameSecret.refreshSecret = sameSecret.accessSecret
	managers := map[string]*TokenManager{"own secrets": newTestTokens(), "same secret": sameSecret}

	for name, m := range managers {
		t.Run(name, func(t *testing.T) {
			pair, err := m.Issue(42)
			if err != nil {
				t.Fatal(err)
			}
			tokens := map[TokenType]string{TokenAccess: pair.AccessToken, TokenRefresh: pair.RefreshToken}
			for typ, token := range tokens {
				for _, want := range []TokenType{TokenAccess, TokenRefresh} {
					_, err := m.Parse(token, want)
					switch {
					case typ == want && err != nil:
						t.Errorf("Parse(%s token, %q) refused it: %v", typ, want, err)
					case typ != want && err == nil:
						t.Errorf("Parse(%s token, %q) accepted it", typ, want)
					}
				}
			}
		})
	}
}

func TestParseUsesTheManagersClock(t *testing.T) {
	m := newTestTokens()
	pair, err := m.Issue(42)
	if err != nil {
		t.Fatal(err)
	}

	m.now = func() time.Time { return pair.AccessExpiresAt.Add(time.Second) }
	if _, err := m.Parse(pair.AccessToken, TokenAccess); !errors.Is(err, jwt.ErrTokenExpired) {
		t.Errorf("access token a second after expiry: got %v, want ErrTokenExpired", err)
	}
	if _, err := m.Parse(pair.RefreshToken, TokenRefresh); err != nil {
		t.Errorf("refresh token must still be valid: %v", err)
	}
}

func TestParseRejects(t *testing.T) {
	m := newTestTokens()
	sign := func(method jwt.SigningMethod, key any, claims Claims) string {
		token, err := jwt.NewWithClaims(method, claims).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	valid := Claims{
		Type: TokenAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "studya",
			Subject:   "42",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	// If these were refused, every case below would pass for the wrong reason.
	if _, err := m.Parse(sign(jwt.SigningMethodHS256, m.accessSecret, valid), TokenAccess); err != nil {
		t.Fatalf("valid claims refused: %v", err)
	}
	expired, noExpiry, otherIssuer, noType := valid, valid, valid, valid
	expired.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	noExpiry.ExpiresAt = nil
	otherIssuer.Issuer = "someone-else"
	noType.Type = ""

	tests := map[string]string{
		"not a JWT":          "not-a-jwt",
		"other secret":       sign(jwt.SigningMethodHS256, []byte("some-other-secret-of-32-characters"), valid),
		"HS512, same secret": sign(jwt.SigningMethodHS512, m.accessSecret, valid),
		"alg none":           sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid),
		"expired":            sign(jwt.SigningMethodHS256, m.accessSecret, expired),
		"no expiry":          sign(jwt.SigningMethodHS256, m.accessSecret, noExpiry),
		"other issuer":       sign(jwt.SigningMethodHS256, m.accessSecret, otherIssuer),
		// Signed with the access secret, so only the missing type claim gives it away.
		"no type": sign(jwt.SigningMethodHS256, m.accessSecret, noType),
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			if c, err := m.Parse(token, TokenAccess); err == nil {
				t.Errorf("accepted: %+v", c)
			}
		})
	}

	if _, err := m.Parse(sign(jwt.SigningMethodHS256, m.accessSecret, valid), "admin"); err == nil {
		t.Error("Parse accepted an unknown token type")
	}
}

func TestUserIDFromClaims(t *testing.T) {
	claims := func(subject string) *Claims {
		return &Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: subject}}
	}
	if id, err := UserIDFromClaims(claims("42")); err != nil || id != 42 {
		t.Errorf("UserIDFromClaims(42) = %d, %v", id, err)
	}
	for _, subject := range []string{"", "ann", "4.2", "99999999999999999999"} {
		if id, err := UserIDFromClaims(claims(subject)); err == nil {
			t.Errorf("UserIDFromClaims(%q) = %d, want an error", subject, id)
		}
	}
}

// parseUserID is Parse followed by UserIDFromClaims, for tests that only need
// to know whose token it is.
func (m *TokenManager) parseUserID(token string, want TokenType) (int64, error) {
	claims, err := m.Parse(token, want)
	if err != nil {
		return 0, err
	}
	return UserIDFromClaims(claims)
}
