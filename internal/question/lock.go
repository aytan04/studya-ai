package question

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Locker lets one AI job run on a thing at a time, so a double click cannot
// ask the AI twice: one generation per workbench, one regeneration per
// question. RedisLocker is one, and tests pass a fake.
type Locker interface {
	// Lock takes the lock named key for at most ttl. ok is false when another
	// job holds it. Call unlock once the job is over.
	Lock(ctx context.Context, key string, ttl time.Duration) (unlock func(), ok bool, err error)
}

const (
	// generationLockTTL and regenerationLockTTL are the longest a lock lasts.
	// A job gives its lock back when it ends: the expiry only frees a lock
	// whose server stopped in the middle. Each is longer than its job can
	// take (generateBudget and saveTimeout together), so a lock never expires
	// while its job runs.
	generationLockTTL   = 3 * time.Minute
	regenerationLockTTL = 2 * time.Minute
	// unlockTimeout: giving a lock back.
	unlockTimeout = 5 * time.Second
)

// generationLockKey is the name of the lock of a workbench's generation.
func generationLockKey(workbenchID int64) string {
	return "ai:gen:workbench:" + strconv.FormatInt(workbenchID, 10)
}

// regenerationLockKey is the name of the lock of a question's regeneration.
func regenerationLockKey(questionID int64) string {
	return "ai:regen:question:" + strconv.FormatInt(questionID, 10)
}

// RedisLocker keeps the locks in Redis, so every server of the app shares
// them. A lock is a key that holds a random token of the job that took it.
type RedisLocker struct {
	rdb    *redis.Client
	logger *slog.Logger
}

var _ Locker = (*RedisLocker)(nil)

func NewRedisLocker(rdb *redis.Client, logger *slog.Logger) *RedisLocker {
	return &RedisLocker{rdb: rdb, logger: logger}
}

// Lock sets the key to a new token, only if it is not set (SET NX), for ttl.
// The token tells this job's lock from the one that may hold the key after
// this one has expired.
func (l *RedisLocker) Lock(ctx context.Context, key string, ttl time.Duration) (func(), bool, error) {
	if l.rdb == nil {
		return nil, false, errors.New("no Redis client for the AI locks")
	}
	token := rand.Text()
	ok, err := l.rdb.SetNX(ctx, key, token, ttl).Result()
	if err != nil {
		return nil, false, fmt.Errorf("set %s: %w", key, err)
	}
	if !ok {
		return nil, false, nil
	}
	return func() { l.unlock(ctx, key, token, ttl) }, true, nil
}

// unlockScript deletes KEYS[1] only while it holds ARGV[1], the token of the
// job that gives the lock back: a lock that expired, and that another job
// has taken since, stays. Redis runs a script as one step, so nothing can
// change the key between its GET and its DEL. It is the script of
// auth.RedisResetStore.DeleteIfMatch.
var unlockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
else
	return 0
end`)

// unlock gives the lock back. It has a context of its own: the request's may
// have ended. If it fails, the lock expires after ttl all the same.
func (l *RedisLocker) unlock(ctx context.Context, key, token string, ttl time.Duration) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	if err := unlockScript.Run(ctx, l.rdb, []string{key}, token).Err(); err != nil {
		l.logger.WarnContext(ctx, "an AI lock was not given back; it expires by itself",
			"key", key, "expires_in", ttl, "error", err)
	}
}
