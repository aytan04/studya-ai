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

// Locker lets one generation run per workbench at a time, so a double click
// cannot ask the AI twice: RedisLocker is one, and tests pass a fake.
type Locker interface {
	// Lock takes the workbench's lock. ok is false when another generation
	// holds it. Call unlock once the generation is over.
	Lock(ctx context.Context, workbenchID int64) (unlock func(), ok bool, err error)
}

const (
	// lockTTL is the longest a lock lasts. A generation gives its lock back
	// when it ends: the expiry only frees a workbench whose server stopped in
	// the middle. It is longer than a generation can take (the route's
	// writeDeadline), so a lock never expires while its generation runs.
	lockTTL = 3 * time.Minute
	// unlockTimeout: giving a lock back.
	unlockTimeout = 5 * time.Second
)

// RedisLocker keeps the locks in Redis, so every server of the app shares
// them. A workbench's lock is the key "ai:gen:workbench:<id>", which holds a
// random token of the generation that took it.
type RedisLocker struct {
	rdb    *redis.Client
	logger *slog.Logger
}

var _ Locker = (*RedisLocker)(nil)

func NewRedisLocker(rdb *redis.Client, logger *slog.Logger) *RedisLocker {
	return &RedisLocker{rdb: rdb, logger: logger}
}

// lockKey is the Redis key of the workbench's lock.
func lockKey(workbenchID int64) string {
	return "ai:gen:workbench:" + strconv.FormatInt(workbenchID, 10)
}

// Lock sets the key to a new token, only if it is not set (SET NX), for
// lockTTL. The token tells this generation's lock from the one that may hold
// the key after this one has expired.
func (l *RedisLocker) Lock(ctx context.Context, workbenchID int64) (func(), bool, error) {
	if l.rdb == nil {
		return nil, false, errors.New("no Redis client for the generation locks")
	}
	key, token := lockKey(workbenchID), rand.Text()
	ok, err := l.rdb.SetNX(ctx, key, token, lockTTL).Result()
	if err != nil {
		return nil, false, fmt.Errorf("set %s: %w", key, err)
	}
	if !ok {
		return nil, false, nil
	}
	return func() { l.unlock(ctx, key, token) }, true, nil
}

// unlockScript deletes KEYS[1] only while it holds ARGV[1], the token of the
// generation that gives the lock back: a lock that expired, and that another
// generation has taken since, stays. Redis runs a script as one step, so
// nothing can change the key between its GET and its DEL. It is the script
// of auth.RedisResetStore.DeleteIfMatch.
var unlockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
else
	return 0
end`)

// unlock gives the lock back. It has a context of its own: the request's may
// have ended. If it fails, the lock expires after lockTTL all the same.
func (l *RedisLocker) unlock(ctx context.Context, key, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	if err := unlockScript.Run(ctx, l.rdb, []string{key}, token).Err(); err != nil {
		l.logger.WarnContext(ctx, "a workbench's generation lock was not given back; it expires by itself",
			"key", key, "expires_in", lockTTL, "error", err)
	}
}
