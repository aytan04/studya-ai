package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// newTestResetStore returns a RedisResetStore on newTestRedis, and that Redis.
func newTestResetStore(t *testing.T) (*RedisResetStore, *miniredis.Miniredis) {
	t.Helper()
	rdb, mr := newTestRedis(t)
	return NewRedisResetStore(rdb), mr
}

// mustIssueResetToken is issueResetToken for user 42, valid for a minute.
func mustIssueResetToken(t *testing.T, store ResetStore) string {
	t.Helper()
	token, err := issueResetToken(context.Background(), store, 42, time.Minute)
	if err != nil {
		t.Fatalf("issueResetToken: %v", err)
	}
	return token
}

// wantResetRefused fails the test unless err is the 400 every reset token that
// does not work gets: one message for every reason, so the client cannot learn which.
func wantResetRefused(t *testing.T, err error) {
	t.Helper()
	if got := wantAppError(t, err, http.StatusBadRequest).Message; got != "Invalid or expired reset token" {
		t.Errorf("got message %q, want the one every refused reset token gets", got)
	}
}

// wantServiceUnavailable fails the test unless err is the 503 for Redis being down.
func wantServiceUnavailable(t *testing.T, err error) {
	t.Helper()
	if got := wantAppError(t, err, http.StatusServiceUnavailable).Message; got != "Service temporarily unavailable" {
		t.Errorf("got message %q, want \"Service temporarily unavailable\"", got)
	}
}

// wantResetAccepted fails the test unless consumeResetToken takes token as user 42's.
func wantResetAccepted(t *testing.T, store ResetStore, token string) {
	t.Helper()
	if userID, err := consumeResetToken(context.Background(), store, token); userID != 42 || err != nil {
		t.Errorf("consumeResetToken = %d, %v; want 42, nil", userID, err)
	}
}

func TestNewResetToken(t *testing.T) {
	token, secretHash := newResetToken(42)

	id, secret, ok := strings.Cut(token, ".")
	if !ok || id != "42" {
		t.Fatalf("token %q does not start with \"42.\"", token)
	}
	// 32 bytes are 43 characters in base64url without padding.
	if raw, err := base64.RawURLEncoding.DecodeString(secret); len(secret) != 43 || err != nil || len(raw) != 32 {
		t.Errorf("secret %q is %d characters, %d bytes in unpadded base64url (%v); want 43 for 32", secret, len(secret), len(raw), err)
	}
	if sum := sha256.Sum256([]byte(secret)); secretHash != hex.EncodeToString(sum[:]) {
		t.Errorf("hash = %q, want hex(SHA-256(secret))", secretHash)
	}
	// A link carries it as it is.
	if escaped := url.QueryEscape(token); escaped != token {
		t.Errorf("token %q needs escaping in a URL: %q", token, escaped)
	}
	if other, _ := newResetToken(42); other == token {
		t.Error("two tokens for the same user are the same")
	}
}

// Redis ends up with the secret's SHA-256 in hex, computed here without
// hashResetSecret, and nowhere with the secret itself.
func TestResetTokenStoresOnlyTheHash(t *testing.T) {
	s, mr := newTestResetStore(t)
	token := mustIssueResetToken(t, s)
	_, secret, _ := strings.Cut(token, ".")

	sum := sha256.Sum256([]byte(secret))
	if val, err := mr.Get("auth:reset:42"); val != hex.EncodeToString(sum[:]) || err != nil {
		t.Errorf("auth:reset:42 = %q, %v; want the secret's SHA-256 in hex", val, err)
	}
	for _, key := range mr.Keys() {
		if val, _ := mr.Get(key); strings.Contains(key+val, secret) {
			t.Errorf("Redis holds the raw secret at %s", key)
		}
	}
}

func TestParseResetToken(t *testing.T) {
	token, _ := newResetToken(42)
	_, secret, _ := strings.Cut(token, ".")
	if userID, got, err := parseResetToken(token); userID != 42 || got != secret || err != nil {
		t.Errorf("parseResetToken(%q) = %d, %q, %v; want 42, %q, nil", token, userID, got, err, secret)
	}

	b64 := base64.RawURLEncoding.EncodeToString
	for name, bad := range map[string]string{
		"empty":          "",
		"no dot":         "42" + secret,
		"no user id":     "." + secret,
		"not a number":   "abc." + secret,
		"user id 0":      "0." + secret,
		"negative id":    "-42." + secret,
		"id too big":     "99999999999999999999." + secret, // more than an int64 holds
		"no secret":      "42.",
		"bad base64":     "42." + secret[1:] + "!",
		"padded base64":  "42." + base64.URLEncoding.EncodeToString(make([]byte, 32)),
		"16-byte secret": "42." + b64(make([]byte, 16)),
		"33-byte secret": "42." + b64(make([]byte, 33)),
		// Split at the first ".", so the rest is the secret, and a "." is no base64url.
		"second dot": token + ".x",
	} {
		if userID, got, err := parseResetToken(bad); err == nil {
			t.Errorf("%s: parseResetToken(%q) = %d, %q; want an error", name, bad, userID, got)
		}
	}
}

func TestRedisResetStore(t *testing.T) {
	s, mr := newTestResetStore(t)
	ctx := context.Background()
	const key = "auth:reset:42"

	if _, err := s.Get(ctx, 42); !errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("Get before Save = %v, want ErrResetTokenNotFound", err)
	}
	if err := s.Save(ctx, 42, "hash-1", 30*time.Minute); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if val, err := mr.Get(key); val != "hash-1" || err != nil {
		t.Errorf("%s = %q, %v; want \"hash-1\"", key, val, err)
	}
	if ttl := mr.TTL(key); ttl != 30*time.Minute {
		t.Errorf("%s expires in %v, want 30m", key, ttl)
	}
	if hash, err := s.Get(ctx, 42); hash != "hash-1" || err != nil {
		t.Errorf("Get = %q, %v; want \"hash-1\", nil", hash, err)
	}

	// One token per user: a new one takes the old one's place.
	if err := s.Save(ctx, 42, "hash-2", 30*time.Minute); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if hash, err := s.Get(ctx, 42); hash != "hash-2" || err != nil {
		t.Errorf("Get after a second Save = %q, %v; want \"hash-2\", nil", hash, err)
	}

	mr.FastForward(30 * time.Minute)
	if _, err := s.Get(ctx, 42); !errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("Get after the TTL = %v, want ErrResetTokenNotFound", err)
	}
}

// DeleteIfMatch deletes the key only for the hash it holds.
func TestResetStoreDeleteIfMatch(t *testing.T) {
	s, mr := newTestResetStore(t)
	ctx := context.Background()
	const key = "auth:reset:42"
	if err := s.Save(ctx, 42, "hash", time.Minute); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if deleted, err := s.DeleteIfMatch(ctx, 42, "other-hash"); deleted || err != nil {
		t.Errorf("DeleteIfMatch(another hash) = %v, %v; want false, nil", deleted, err)
	}
	if !mr.Exists(key) {
		t.Fatalf("another hash deleted %s", key)
	}
	if deleted, err := s.DeleteIfMatch(ctx, 42, "hash"); !deleted || err != nil {
		t.Errorf("DeleteIfMatch(the stored hash) = %v, %v; want true, nil", deleted, err)
	}
	if mr.Exists(key) {
		t.Errorf("%s is still there", key)
	}
	if deleted, err := s.DeleteIfMatch(ctx, 42, "hash"); deleted || err != nil {
		t.Errorf("DeleteIfMatch once more = %v, %v; want false, nil", deleted, err)
	}
}

// A TTL of 0 or less would make Redis keep the token forever.
func TestResetStoreRefusesTokensThatNeverExpire(t *testing.T) {
	s, mr := newTestResetStore(t)

	for _, ttl := range []time.Duration{0, -time.Minute} {
		if err := s.Save(context.Background(), 42, "hash", ttl); err == nil {
			t.Errorf("Save with TTL %v succeeded", ttl)
		}
	}
	if keys := mr.Keys(); len(keys) != 0 {
		t.Errorf("stored %v, want nothing", keys)
	}
}

// With Redis closed the store says so with an error. Get's error is not
// ErrResetTokenNotFound: Redis being down does not mean the token is gone.
func TestResetStoreReturnsRedisErrors(t *testing.T) {
	s, mr := newTestResetStore(t)
	mr.Close()
	ctx := context.Background()

	if err := s.Save(ctx, 42, "hash", time.Minute); err == nil {
		t.Error("Save succeeded with Redis closed")
	}
	if _, err := s.Get(ctx, 42); err == nil || errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("Get = %v with Redis closed, want another error", err)
	}
	if deleted, err := s.DeleteIfMatch(ctx, 42, "hash"); err == nil {
		t.Errorf("DeleteIfMatch = %v, nil with Redis closed; want an error", deleted)
	}
}

func TestResetTokenWorksOnce(t *testing.T) {
	s, _ := newTestResetStore(t)
	token := mustIssueResetToken(t, s)

	wantResetAccepted(t, s, token)
	_, err := consumeResetToken(context.Background(), s, token)
	wantResetRefused(t, err)
	if !errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("second use: %v, want ErrResetTokenNotFound as the cause", err)
	}
}

// A wrong secret is refused and leaves the real token alone: otherwise anyone
// could cancel someone else's reset.
func TestWrongResetTokenKeepsTheRealOne(t *testing.T) {
	s, _ := newTestResetStore(t)
	token := mustIssueResetToken(t, s)

	guess, _ := newResetToken(42) // the right form and user, another secret
	_, err := consumeResetToken(context.Background(), s, guess)
	wantResetRefused(t, err)
	wantResetAccepted(t, s, token)
}

func TestOnlyTheNewestResetTokenWorks(t *testing.T) {
	s, _ := newTestResetStore(t)
	first := mustIssueResetToken(t, s)
	second := mustIssueResetToken(t, s)

	_, err := consumeResetToken(context.Background(), s, first)
	wantResetRefused(t, err)
	wantResetAccepted(t, s, second)
}

func TestExpiredResetToken(t *testing.T) {
	s, mr := newTestResetStore(t)
	token := mustIssueResetToken(t, s)
	mr.FastForward(time.Minute)

	_, err := consumeResetToken(context.Background(), s, token)
	wantResetRefused(t, err)
}

// Tokens not of the form "<user id>.<secret>", or with another user's id, get
// the same 400 as every other token that does not work (a panic would fail the
// test), and use nothing up.
func TestMalformedResetTokens(t *testing.T) {
	s, _ := newTestResetStore(t)
	token := mustIssueResetToken(t, s)
	_, secret, _ := strings.Cut(token, ".")

	for _, bad := range []string{
		"", "abc", "5.", ".xyz", "x.y", "42", "42.", "abc." + secret, "43." + secret,
		"42." + strings.Repeat(secret, 1000), // too long
	} {
		_, err := consumeResetToken(context.Background(), s, bad)
		wantResetRefused(t, err)
	}
	wantResetAccepted(t, s, token)
}

// raceStore calls between after each Get, the way another request can act
// between consumeResetToken's check and its delete.
type raceStore struct {
	ResetStore
	between func()
}

func (s raceStore) Get(ctx context.Context, userID int64) (string, error) {
	hash, err := s.ResetStore.Get(ctx, userID)
	s.between()
	return hash, err
}

// Of two requests with the same token, the one whose delete comes second is
// refused, although its check passed.
func TestResetTokenUsedInTheMeantime(t *testing.T) {
	s, _ := newTestResetStore(t)
	token := mustIssueResetToken(t, s)
	racing := raceStore{ResetStore: s, between: func() { wantResetAccepted(t, s, token) }}

	_, err := consumeResetToken(context.Background(), racing, token)
	wantResetRefused(t, err)
}

// A newer token stored between the check and the delete survives: the old token
// is refused, and the new one works.
func TestResetTokenReplacedInTheMeantime(t *testing.T) {
	s, _ := newTestResetStore(t)
	old := mustIssueResetToken(t, s)
	var newer string
	racing := raceStore{ResetStore: s, between: func() { newer = mustIssueResetToken(t, s) }}

	_, err := consumeResetToken(context.Background(), racing, old)
	wantResetRefused(t, err)
	wantResetAccepted(t, s, newer)
}

// Many requests with one token at once: exactly one gets through.
func TestResetTokenWorksOnceUnderConcurrency(t *testing.T) {
	s, _ := newTestResetStore(t)
	token := mustIssueResetToken(t, s)

	var wg sync.WaitGroup
	var accepted atomic.Int32
	for range 20 {
		wg.Go(func() {
			if _, err := consumeResetToken(context.Background(), s, token); err == nil {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := accepted.Load(); n != 1 {
		t.Errorf("%d requests used the token, want 1", n)
	}
}

// With Redis down a token cannot be checked. That is 503, as for the
// blocklist, not a 400 for a token the client got wrong.
func TestConsumeResetTokenWithRedisDown(t *testing.T) {
	for name, closeAfterGet := range map[string]bool{"before the check": false, "before the delete": true} {
		t.Run(name, func(t *testing.T) {
			s, mr := newTestResetStore(t)
			token := mustIssueResetToken(t, s)
			var store ResetStore = s
			if closeAfterGet {
				store = raceStore{ResetStore: s, between: mr.Close}
			} else {
				mr.Close()
			}

			_, err := consumeResetToken(context.Background(), store, token)
			wantServiceUnavailable(t, err)
		})
	}
}
