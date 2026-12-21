// Package ratelimit limits how many requests a client may send. The counts live
// in Redis (redis_rate, which uses GCRA), so every instance of the server
// shares them.
package ratelimit

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/response"
)

// Limiter counts requests. *redis_rate.Limiter is one; tests use a fake.
type Limiter interface {
	Allow(ctx context.Context, key string, limit redis_rate.Limit) (*redis_rate.Result, error)
}

var _ Limiter = (*redis_rate.Limiter)(nil)

// KeyFunc says whom a request counts against.
type KeyFunc func(c *gin.Context) string

// ByIP counts requests per client IP. Behind a proxy that needs
// TRUSTED_PROXIES: without it every request seems to come from the proxy.
func ByIP(c *gin.Context) string { return c.ClientIP() }

// ByUser counts requests per signed-in user. Use it only behind RequireAuth:
// anywhere else MustCurrentUser panics.
func ByUser(c *gin.Context) string {
	return strconv.FormatInt(auth.MustCurrentUser(c).UserID, 10)
}

// Middleware lets a request through while its key is within limit, counted
// under "rl:<name>:<key>" (redis_rate puts its own "rate:" in front). When
// Redis answers, the response carries X-RateLimit-Limit and
// X-RateLimit-Remaining; a request over the limit gets 429 and Retry-After.
func Middleware(l Limiter, name string, limit redis_rate.Limit, key KeyFunc, logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		res, err := l.Allow(ctx, "rl:"+name+":"+key(c), limit)
		if err != nil {
			// Fail open, while the token blocklist fails closed (see
			// auth.Authenticator.Authenticate). The blocklist protects security:
			// a token it cannot check may have been revoked. The limiter only
			// protects capacity, and a Redis problem must not lock every user
			// out of login.
			logger.WarnContext(ctx, "rate limiter unavailable, request let through",
				"limit", name, "request_id", response.RequestIDFrom(ctx), "error", err)
			return
		}
		c.Header("X-RateLimit-Limit", strconv.Itoa(limit.Rate))
		c.Header("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		if res.Allowed == 0 {
			// Whole seconds, rounded up, so a client that waits that long gets in.
			c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(res.RetryAfter.Seconds())))))
			_ = c.Error(errors.New("rate limit " + name + " exceeded")) // for the request log, which reads c.Errors
			response.Abort(c, response.TooManyRequests())
		}
	}
}

// Builder makes the middleware for each Rule, so the router names the limiter
// and logger once. Enabled is RATE_LIMIT_ENABLED.
type Builder struct {
	Limiter Limiter
	Logger  *slog.Logger
	Enabled bool
}

// For returns the middleware for rule. With Enabled false it only calls
// c.Next: nothing is counted, and no X-RateLimit headers go out.
func (b Builder) For(rule Rule) gin.HandlerFunc {
	if !b.Enabled {
		return func(c *gin.Context) { c.Next() }
	}
	return Middleware(b.Limiter, rule.Name, rule.Limit, rule.Key, b.Logger)
}
