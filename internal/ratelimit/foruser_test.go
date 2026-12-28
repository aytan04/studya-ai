package ratelimit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/response"
)

// Builder.ForUser, the count that a service makes itself (the question
// service's "ai-generate").

// limitRecorder answers every Allow with res or err, and records the key and
// the limit it was asked about.
type limitRecorder struct {
	res    *redis_rate.Result
	err    error
	keys   []string
	limits []redis_rate.Limit
}

func (l *limitRecorder) Allow(_ context.Context, key string, limit redis_rate.Limit) (*redis_rate.Result, error) {
	l.keys = append(l.keys, key)
	l.limits = append(l.limits, limit)
	return l.res, l.err
}

// Within the limit it counts the user under the key that Middleware with
// ByUser would use, against the rule's limit, and lets the request through.
func TestForUserWithinTheLimit(t *testing.T) {
	l := &limitRecorder{res: &redis_rate.Result{Allowed: 1, Remaining: 9, RetryAfter: -1}}
	count := Builder{Limiter: l, Logger: testLogger, Enabled: true}.ForUser(AIGenerate)
	if err := count(context.Background(), 42); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if strings.Join(l.keys, ",") != "rl:ai-generate:42" || len(l.limits) != 1 || l.limits[0] != AIGenerate.Limit {
		t.Errorf("counted %q with %v, want rl:ai-generate:42 with %v", l.keys, l.limits, AIGenerate.Limit)
	}
}

// Over the limit it is a 429 with the wait, which response.Abort sends as
// Retry-After: at least a second, as Middleware sends it.
func TestForUserOverTheLimit(t *testing.T) {
	for _, tt := range []struct{ retryAfter, want time.Duration }{
		{6 * time.Minute, 6 * time.Minute},
		{0, time.Second},
	} {
		l := &limitRecorder{res: &redis_rate.Result{Allowed: 0, Remaining: 0, RetryAfter: tt.retryAfter}}
		err := Builder{Limiter: l, Logger: testLogger, Enabled: true}.ForUser(AIGenerate)(context.Background(), 42)
		var appErr *response.AppError
		if !errors.As(err, &appErr) || appErr.Status != http.StatusTooManyRequests ||
			appErr.Message != "Too many requests, try again later" || appErr.RetryAfter != tt.want {
			t.Errorf("RetryAfter %v: err = %#v, want a 429 with RetryAfter %v", tt.retryAfter, err, tt.want)
			continue
		}
		// The request log names the limit.
		if !strings.Contains(err.Error(), "rate limit ai-generate exceeded") {
			t.Errorf("err = %q, want the limit's name in it", err)
		}
	}
}

// With Redis down the request goes through, and the log says which limit
// could not count it: the same as Middleware.
func TestForUserFailsOpen(t *testing.T) {
	var logs bytes.Buffer
	l := &limitRecorder{err: errors.New("dial tcp: connection refused")}
	count := Builder{Limiter: l, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Enabled: true}.ForUser(AIGenerate)
	if err := count(context.Background(), 42); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "limit=ai-generate") {
		t.Errorf("got log %q, want a warning with limit=ai-generate", log)
	}
}

// RATE_LIMIT_ENABLED=false: nothing is counted, so nothing is refused.
func TestForUserWhenTurnedOff(t *testing.T) {
	l := &limitRecorder{res: &redis_rate.Result{Allowed: 0}}
	count := Builder{Limiter: l, Logger: testLogger, Enabled: false}.ForUser(AIGenerate)
	if err := count(context.Background(), 42); err != nil || len(l.keys) != 0 {
		t.Errorf("err = %v, counted %q; want nil, nothing counted", err, l.keys)
	}
}

// The real redis_rate limiter, on miniredis: the "ai-generate" limit lets a
// user generate 10 times in an hour, refuses the 11th, and counts another
// user apart.
func TestAIGenerateLimitWithRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	count := Builder{Limiter: redis_rate.NewLimiter(rdb), Logger: testLogger, Enabled: true}.ForUser(AIGenerate)
	ctx := context.Background()

	for i := 1; i <= 10; i++ {
		if err := count(ctx, 7); err != nil {
			t.Fatalf("generation %d: err = %v, want nil", i, err)
		}
	}
	err := count(ctx, 7)
	var appErr *response.AppError
	// 10 an hour is one every 6 minutes, so the 11th may come again in at most 6.
	if !errors.As(err, &appErr) || appErr.Status != http.StatusTooManyRequests || appErr.RetryAfter <= 0 || appErr.RetryAfter > 6*time.Minute {
		t.Fatalf("generation 11: err = %v, want a 429 with a wait of up to 6 minutes", err)
	}
	if err := count(ctx, 8); err != nil {
		t.Errorf("another user: err = %v, want nil", err)
	}
	if !mr.Exists("rate:rl:ai-generate:7") {
		t.Errorf("got keys %q, want rate:rl:ai-generate:7", mr.Keys())
	}
}

// The real redis_rate limiter, on miniredis: "ai-regenerate" and "export"
// each let a user through 30 times in an hour and refuse the 31st, under
// keys of their own, so neither uses up the other, nor "ai-generate".
func TestRegenerateAndExportLimitsWithRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	b := Builder{Limiter: redis_rate.NewLimiter(rdb), Logger: testLogger, Enabled: true}
	ctx := context.Background()

	for _, rule := range []Rule{AIRegenerate, Export} {
		count := b.ForUser(rule)
		for i := 1; i <= 30; i++ {
			if err := count(ctx, 7); err != nil {
				t.Fatalf("%s %d: err = %v, want nil", rule.Name, i, err)
			}
		}
		err := count(ctx, 7)
		var appErr *response.AppError
		// 30 an hour is one every 2 minutes.
		if !errors.As(err, &appErr) || appErr.Status != http.StatusTooManyRequests || appErr.RetryAfter <= 0 || appErr.RetryAfter > 2*time.Minute {
			t.Errorf("%s 31: err = %v, want a 429 with a wait of up to 2 minutes", rule.Name, err)
		}
		if !mr.Exists("rate:rl:" + rule.Name + ":7") {
			t.Errorf("got keys %q, want rate:rl:%s:7", mr.Keys(), rule.Name)
		}
	}
	if AIRegenerate.Name != "ai-regenerate" || Export.Name != "export" {
		t.Errorf("names %q and %q, want ai-regenerate and export", AIRegenerate.Name, Export.Name)
	}
	if err := b.ForUser(AIGenerate)(ctx, 7); err != nil {
		t.Errorf("ai-generate after the others: err = %v, want nil", err)
	}
}

// "quiz-attempt" lets a user through 60 times in an hour and refuses the
// 61st, under a key of its own: it uses up no other limit.
func TestQuizAttemptLimitWithRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	b := Builder{Limiter: redis_rate.NewLimiter(rdb), Logger: testLogger, Enabled: true}
	ctx := context.Background()

	count := b.ForUser(QuizAttempt)
	for i := 1; i <= 60; i++ {
		if err := count(ctx, 7); err != nil {
			t.Fatalf("attempt %d: err = %v, want nil", i, err)
		}
	}
	err := count(ctx, 7)
	var appErr *response.AppError
	// 60 an hour is one a minute.
	if !errors.As(err, &appErr) || appErr.Status != http.StatusTooManyRequests || appErr.RetryAfter <= 0 || appErr.RetryAfter > time.Minute {
		t.Errorf("attempt 61: err = %v, want a 429 with a wait of up to a minute", err)
	}
	if QuizAttempt.Name != "quiz-attempt" || !slices.Equal(mr.Keys(), []string{"rate:rl:quiz-attempt:7"}) {
		t.Errorf("name %q, keys %q; want quiz-attempt and only its own key", QuizAttempt.Name, mr.Keys())
	}
	if err := count(ctx, 8); err != nil {
		t.Errorf("another user: err = %v, want nil", err)
	}
}

// The chat's limit: "ai-chat", 30 messages an hour, a budget of its own.
func TestTheAIChatRule(t *testing.T) {
	if AIChat.Name != "ai-chat" || AIChat.Limit != redis_rate.PerHour(30) {
		t.Errorf("AIChat = %q, %v; want ai-chat, 30 an hour", AIChat.Name, AIChat.Limit)
	}
	l := &limitRecorder{res: &redis_rate.Result{Allowed: 1, Remaining: 29, RetryAfter: -1}}
	if err := (Builder{Limiter: l, Logger: testLogger, Enabled: true}).ForUser(AIChat)(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	if strings.Join(l.keys, ",") != "rl:ai-chat:42" || len(l.limits) != 1 || l.limits[0] != redis_rate.PerHour(30) {
		t.Errorf("counted %q with %v, want rl:ai-chat:42 with 30 an hour", l.keys, l.limits)
	}
}
