package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/response"
)

// Blocklist holds the tokens revoked before they expire, by their "jti" claim,
// so a token can be refused although its signature and expiry are fine.
type Blocklist interface {
	// Revoke puts jti on the list until expiresAt, the token's expiry.
	Revoke(ctx context.Context, jti string, expiresAt time.Time) error
	// IsRevoked reports whether jti is on the list. If it cannot tell, it
	// returns an error, which callers must never take for "not revoked".
	IsRevoked(ctx context.Context, jti string) (bool, error)
}

// RedisBlocklist keeps the list in Redis, one key per revoked token. Each key
// expires with its token: after that, Parse refuses the token without the list.
type RedisBlocklist struct {
	rdb *redis.Client
	now func() time.Time
}

var _ Blocklist = (*RedisBlocklist)(nil)

// NewRedisBlocklist uses the clock (time.Now); tests can replace b.now.
func NewRedisBlocklist(rdb *redis.Client) *RedisBlocklist {
	return &RedisBlocklist{rdb: rdb, now: time.Now}
}

// blocklistKey is the Redis key whose presence marks the token jti as revoked.
func blocklistKey(jti string) string {
	return "auth:blocklist:" + jti
}

// Revoke stores the key for as long as the token could still be used.
func (b *RedisBlocklist) Revoke(ctx context.Context, jti string, expiresAt time.Time) error {
	ttl := expiresAt.Sub(b.now())
	if ttl <= 0 {
		// The token has expired, so there is nothing to revoke. Set must not get
		// this TTL anyway: it reads 0 or less as "keep the key forever".
		return nil
	}
	if err := b.rdb.Set(ctx, blocklistKey(jti), "1", ttl).Err(); err != nil {
		return fmt.Errorf("revoke token %s: %w", jti, err)
	}
	return nil
}

// IsRevoked asks Redis whether the key exists.
func (b *RedisBlocklist) IsRevoked(ctx context.Context, jti string) (bool, error) {
	n, err := b.rdb.Exists(ctx, blocklistKey(jti)).Result()
	if err != nil {
		return false, fmt.Errorf("check if token %s is revoked: %w", jti, err)
	}
	return n > 0, nil
}

// blocklistDown is the answer when the blocklist cannot be reached: 503, with
// the cause in the log. A token that cannot be checked does not get in, and a
// logout that cannot revoke must say so.
func blocklistDown(ctx context.Context, logger *slog.Logger, userID int64, err error) *response.AppError {
	logger.ErrorContext(ctx, "token blocklist unavailable",
		"user_id", userID, "request_id", response.RequestIDFrom(ctx), "error", err)
	// err stays in the AppError for Sentry, which gets the cause of a 5xx;
	// the client reads only Message.
	return &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service temporarily unavailable", Err: err}
}
