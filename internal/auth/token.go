package auth

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TokenConfig holds the secret and lifetime of each token kind. The secrets
// must differ, or a refresh token would also pass as an access token.
type TokenConfig struct {
	AccessSecret  string
	RefreshSecret string
	AccessTTL     time.Duration
	RefreshTTL    time.Duration
}

// TokenManager issues and checks the JWTs. An access token proves who is calling
// and lives minutes; a refresh token only buys a new access token and lives days.
type TokenManager struct {
	accessSecret  []byte
	refreshSecret []byte
	accessTTL     time.Duration
	refreshTTL    time.Duration
}

func NewTokenManager(cfg TokenConfig) *TokenManager {
	return &TokenManager{
		accessSecret:  []byte(cfg.AccessSecret),
		refreshSecret: []byte(cfg.RefreshSecret),
		accessTTL:     cfg.AccessTTL,
		refreshTTL:    cfg.RefreshTTL,
	}
}

func (m *TokenManager) NewAccessToken(userID int64) (string, error) {
	return newToken(m.accessSecret, m.accessTTL, userID)
}

func (m *TokenManager) NewRefreshToken(userID int64) (string, error) {
	return newToken(m.refreshSecret, m.refreshTTL, userID)
}

// ParseAccessToken checks the token's signature and expiry and returns its user id.
func (m *TokenManager) ParseAccessToken(token string) (int64, error) {
	return parseToken(m.accessSecret, token)
}

// ParseRefreshToken checks the token's signature and expiry and returns its user id.
func (m *TokenManager) ParseRefreshToken(token string) (int64, error) {
	return parseToken(m.refreshSecret, token)
}

func newToken(secret []byte, ttl time.Duration, userID int64) (string, error) {
	now := time.Now()
	claims := jwt.RegisteredClaims{
		Subject:   strconv.FormatInt(userID, 10),
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		// A random id makes every token unique, even two issued in the same second,
		// so a rotated refresh token never equals the one it replaces.
		ID: rand.Text(),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
}

func parseToken(secret []byte, token string) (int64, error) {
	var claims jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return secret, nil },
		// Only HS256: a token cannot choose another algorithm (or "none") for itself.
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return 0, err
	}
	userID, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("token subject %q is not a user id", claims.Subject)
	}
	return userID, nil
}
