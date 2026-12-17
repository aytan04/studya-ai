package auth

import (
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/aytan04/studya/internal/config"
)

// TokenType is the "type" claim. Parse checks it, so a token of one type is
// refused where the other is wanted, whatever secret signed it.
type TokenType string

const (
	TokenAccess  TokenType = "access"
	TokenRefresh TokenType = "refresh"
)

// issuer is the "iss" claim of every token this API signs.
const issuer = "studya"

// Claims is what a token carries: the standard JWT claims and the token's type.
type Claims struct {
	Type TokenType `json:"type"`
	jwt.RegisteredClaims
}

// TokenManager issues and checks the JWTs. An access token proves who is calling
// and lives minutes; a refresh token only buys a new pair and lives days.
type TokenManager struct {
	accessSecret, refreshSecret []byte
	accessTTL, refreshTTL       time.Duration
	now                         func() time.Time
}

// NewTokenManager uses the clock (time.Now); tests can replace m.now.
func NewTokenManager(cfg *config.Config) *TokenManager {
	return &TokenManager{
		accessSecret:  []byte(cfg.JWTAccessSecret),
		refreshSecret: []byte(cfg.JWTRefreshSecret),
		accessTTL:     cfg.JWTAccessTTL,
		refreshTTL:    cfg.JWTRefreshTTL,
		now:           time.Now,
	}
}

// TokenPair is what Issue returns. The expiry times match the tokens' "exp"
// claims, which hold whole seconds. RefreshToken is never written to JSON: it
// travels only in the HttpOnly cookie, where page scripts cannot read it.
type TokenPair struct {
	AccessToken      string    `json:"accessToken"`
	RefreshToken     string    `json:"-"`
	AccessExpiresAt  time.Time `json:"accessExpiresAt"`
	RefreshExpiresAt time.Time `json:"refreshExpiresAt"`
}

// Issue signs a new access token and refresh token for the user.
func (m *TokenManager) Issue(userID int64) (TokenPair, error) {
	now := m.now().UTC() // UTC, like every other time the API sends
	var pair TokenPair
	var err error
	if pair.AccessToken, pair.AccessExpiresAt, err = m.sign(userID, TokenAccess, now); err != nil {
		return TokenPair{}, err
	}
	if pair.RefreshToken, pair.RefreshExpiresAt, err = m.sign(userID, TokenRefresh, now); err != nil {
		return TokenPair{}, err
	}
	return pair, nil
}

// sign makes one HS256 token of type typ and returns it with its expiry time.
func (m *TokenManager) sign(userID int64, typ TokenType, now time.Time) (string, time.Time, error) {
	secret, ttl, err := m.secretAndTTL(typ)
	if err != nil {
		return "", time.Time{}, err
	}
	expiresAt := jwt.NewNumericDate(now.Add(ttl))
	claims := Claims{
		Type: typ,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:  issuer,
			Subject: strconv.FormatInt(userID, 10),
			// A random id makes every token unique, even two issued in the same second,
			// so a rotated refresh token never equals the one it replaces.
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: expiresAt,
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expiresAt.Time, nil
}

// Parse checks a token's signature, algorithm, issuer, expiry and type, and
// returns its claims. want picks the secret to check the signature with. The
// error only says why for the log: callers answer 401 to any of them.
func (m *TokenManager) Parse(token string, want TokenType) (*Claims, error) {
	secret, _, err := m.secretAndTTL(want)
	if err != nil {
		return nil, err
	}
	claims := &Claims{}
	_, err = jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return secret, nil },
		// Only HS256: a token cannot choose another algorithm (or "none") for itself.
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithTimeFunc(m.now),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, err
	}
	// The two secrets differ, so the signature check already refuses a token of
	// the other type. This check keeps it so even if they were ever the same.
	if claims.Type != want {
		return nil, fmt.Errorf("got a %q token, want %q", claims.Type, want)
	}
	return claims, nil
}

// UserIDFromClaims returns the id of the user the token was issued to.
func UserIDFromClaims(c *Claims) (int64, error) {
	id, err := strconv.ParseInt(c.Subject, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("token subject %q is not a user id", c.Subject)
	}
	return id, nil
}

// parseUserID is Parse followed by UserIDFromClaims.
func (m *TokenManager) parseUserID(token string, want TokenType) (int64, error) {
	claims, err := m.Parse(token, want)
	if err != nil {
		return 0, err
	}
	return UserIDFromClaims(claims)
}

// secretAndTTL returns what tokens of type t are signed with and how long they live.
func (m *TokenManager) secretAndTTL(t TokenType) ([]byte, time.Duration, error) {
	switch t {
	case TokenAccess:
		return m.accessSecret, m.accessTTL, nil
	case TokenRefresh:
		return m.refreshSecret, m.refreshTTL, nil
	}
	return nil, 0, fmt.Errorf("unknown token type %q", t)
}
