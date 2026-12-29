package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// Password reset: ForgotPassword emails a link with a reset token, and
// ResetPassword trades the token for a new password.
//
// A token is "<userID>.<secret>": the user id says whose stored hash to check,
// and the secret is 32 random bytes in base64url without padding, so the token
// goes into a link as it is. Only the secret's hash is stored, at
// auth:reset:<userID>, for PASSWORD_RESET_TTL. A user has one token at a time,
// the newest, and it works once.

// PasswordReset is what ForgotPassword and ResetPassword need.
type PasswordReset struct {
	Store       ResetStore    // the tokens' hashes
	Mailer      mail.Sender   // sends the links
	TTL         time.Duration // how long a link works: PASSWORD_RESET_TTL
	FrontendURL string        // where the links point: FRONTEND_URL
}

// resetSecretBytes is the secret's length. 256 random bits cannot be guessed,
// which is also why a fast SHA-256 is enough to store it: a slow hash like
// argon2id is for secrets people choose, which can be.
const resetSecretBytes = 32

// ErrResetTokenNotFound is what ResetStore.Get returns for a user without a
// reset token: none was asked for, it expired, or it was used.
var ErrResetTokenNotFound = errors.New("no reset token for this user: never asked for, expired or used")

var (
	errResetTokenMismatch = errors.New("reset token does not match the stored one: a wrong guess, or replaced by a newer one")
	errResetTokenGone     = errors.New("reset token was used, replaced or expired between the check and the delete")
)

// invalidResetToken is the one answer every reset token that does not work
// gets, so the client cannot learn why. cause only goes to the log.
func invalidResetToken(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusBadRequest, Message: "Invalid or expired reset token", Err: cause}
}

// resetStoreDown is the answer when the reset tokens cannot be reached: 503,
// as when the blocklist cannot. cause goes to the log with the request.
func resetStoreDown(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service temporarily unavailable", Err: cause}
}

// ResetStore keeps the hash of each user's reset token. It is an interface so
// tests can pass a fake.
type ResetStore interface {
	// Save stores secretHash as userID's token for ttl, in place of the one
	// before, if any.
	Save(ctx context.Context, userID int64, secretHash string, ttl time.Duration) error
	// Get returns the hash stored for userID, or ErrResetTokenNotFound.
	Get(ctx context.Context, userID int64) (string, error)
	// DeleteIfMatch deletes userID's token only if its hash is still
	// secretHash, in one step, and reports whether it did.
	DeleteIfMatch(ctx context.Context, userID int64, secretHash string) (bool, error)
}

// RedisResetStore keeps the hashes in Redis, one key per user. Each key expires
// with its token, so a token never used leaves nothing behind.
type RedisResetStore struct {
	rdb *redis.Client
}

var _ ResetStore = (*RedisResetStore)(nil)

func NewRedisResetStore(rdb *redis.Client) *RedisResetStore {
	return &RedisResetStore{rdb: rdb}
}

// resetKey is the Redis key that holds userID's reset token hash.
func resetKey(userID int64) string {
	return "auth:reset:" + strconv.FormatInt(userID, 10)
}

// Save overwrites the key, so a new token replaces the old one.
func (s *RedisResetStore) Save(ctx context.Context, userID int64, secretHash string, ttl time.Duration) error {
	if ttl <= 0 {
		// Set reads 0 or less as "keep the key forever": a token that never expires.
		return fmt.Errorf("save reset token of user %d: TTL %v is not positive", userID, ttl)
	}
	if err := s.rdb.Set(ctx, resetKey(userID), secretHash, ttl).Err(); err != nil {
		return fmt.Errorf("save reset token of user %d: %w", userID, err)
	}
	return nil
}

// Get reads the key.
func (s *RedisResetStore) Get(ctx context.Context, userID int64) (string, error) {
	hash, err := s.rdb.Get(ctx, resetKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrResetTokenNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get reset token of user %d: %w", userID, err)
	}
	return hash, nil
}

// deleteIfMatchScript deletes KEYS[1] only while it holds ARGV[1]. Redis runs a
// script as one step, so nothing can change the key between its GET and its DEL.
var deleteIfMatchScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
else
	return 0
end`)

// DeleteIfMatch runs deleteIfMatchScript on the key.
func (s *RedisResetStore) DeleteIfMatch(ctx context.Context, userID int64, secretHash string) (bool, error) {
	deleted, err := deleteIfMatchScript.Run(ctx, s.rdb, []string{resetKey(userID)}, secretHash).Bool()
	if err != nil {
		return false, fmt.Errorf("delete reset token of user %d: %w", userID, err)
	}
	return deleted, nil
}

// newResetToken makes a reset token for userID and returns it with the hash of
// its secret, the only part the store keeps.
func newResetToken(userID int64) (token, secretHash string) {
	b := make([]byte, resetSecretBytes)
	rand.Read(b) // never fails: since Go 1.24 it crashes the program instead
	secret := base64.RawURLEncoding.EncodeToString(b)
	return strconv.FormatInt(userID, 10) + "." + secret, hashResetSecret(secret)
}

// hashResetSecret is what the store keeps of a secret, as the token carries
// it: hex(SHA-256(secret)).
func hashResetSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// parseResetToken splits token at its first "." into the user id and the
// secret, and checks that the secret is 32 bytes in base64url, as
// newResetToken makes it. Whether the secret is right is for the stored hash to
// say; a token of the wrong form does not get that far.
func parseResetToken(token string) (userID int64, secret string, err error) {
	id, secret, ok := strings.Cut(token, ".")
	if !ok {
		return 0, "", errors.New("reset token is not <user id>.<secret>")
	}
	userID, err = strconv.ParseInt(id, 10, 64)
	if err != nil || userID <= 0 {
		return 0, "", errors.New("reset token does not start with a user id")
	}
	raw, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(raw) != resetSecretBytes {
		return 0, "", fmt.Errorf("reset token's secret is not %d bytes in base64url", resetSecretBytes)
	}
	return userID, secret, nil
}

// issueResetToken makes a new reset token for userID and stores its hash for
// ttl, in place of the token before: only the newest link works.
func issueResetToken(ctx context.Context, store ResetStore, userID int64, ttl time.Duration) (string, error) {
	token, secretHash := newResetToken(userID)
	if err := store.Save(ctx, userID, secretHash, ttl); err != nil {
		return "", err
	}
	return token, nil
}

// consumeResetToken checks token against the stored hash and, if it is right,
// uses it up, so it works once. It returns the id of the user it was issued to.
// A wrong token leaves the stored one alone: deleting it would let anyone cancel
// someone else's reset. When Redis cannot be reached, the answer is 503.
func consumeResetToken(ctx context.Context, store ResetStore, token string) (int64, error) {
	userID, secret, err := parseResetToken(token)
	if err != nil {
		return 0, invalidResetToken(err)
	}
	stored, err := store.Get(ctx, userID)
	if errors.Is(err, ErrResetTokenNotFound) {
		return 0, invalidResetToken(err)
	}
	if err != nil {
		return 0, resetStoreDown(err)
	}
	secretHash := hashResetSecret(secret)
	// In constant time, so the time the check takes tells a guess nothing.
	if subtle.ConstantTimeCompare([]byte(secretHash), []byte(stored)) != 1 {
		return 0, invalidResetToken(errResetTokenMismatch)
	}
	// Two requests with the same token can both get this far, but the delete
	// works for one only. It fails too if a newer token replaced this one since
	// the Get: the newer one stays, and only it works.
	deleted, err := store.DeleteIfMatch(ctx, userID, secretHash)
	if err != nil {
		return 0, resetStoreDown(err)
	}
	if !deleted {
		return 0, invalidResetToken(errResetTokenGone)
	}
	return userID, nil
}

// ForgotPassword emails a password reset link to email, if an account has it.
// It returns at once, and always nil: the lookup, the token and the email are
// made in the background (see inBackground). Sending takes time, and an answer
// that took longer for some emails would tell which ones have an account. What
// fails in the background is only logged.
//
// An account without a password, which signs in with Google only, gets a link
// too: that is how it adds a password.
func (s *Service) ForgotPassword(ctx context.Context, email string) error {
	email = normalizeEmail(email)
	s.inBackground(ctx, "send password reset link", func(ctx context.Context) {
		s.sendResetLink(ctx, email)
	})
	return nil
}

// sendResetLink does ForgotPassword's work. It stops silently for an unknown
// email. A failure is logged with the user id and request id only: never the
// email address, the link or the token.
func (s *Service) sendResetLink(ctx context.Context, email string) {
	u, err := s.users.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "password reset: cannot look up the account",
			"request_id", response.RequestIDFrom(ctx), "error", err)
		return
	}
	if err := s.emailResetLink(ctx, u); err != nil {
		s.logger.ErrorContext(ctx, "password reset: cannot send the link",
			"user_id", u.ID, "request_id", response.RequestIDFrom(ctx), "error", err)
		observability.MailFailure(ctx, "send password reset link", err)
		return
	}
	s.logger.InfoContext(ctx, "password reset link sent", "user_id", u.ID, "request_id", response.RequestIDFrom(ctx))
}

// emailResetLink issues u a new reset token, which replaces the one before, and
// emails u the link with it.
func (s *Service) emailResetLink(ctx context.Context, u db.User) error {
	token, err := issueResetToken(ctx, s.reset.Store, u.ID, s.reset.TTL)
	if err != nil {
		return err
	}
	link := s.reset.FrontendURL + "/reset-password?token=" + url.QueryEscape(token)
	m, err := mail.PasswordResetEmail(u.Email, u.Name, link, s.reset.TTL)
	if err != nil {
		return err
	}
	return s.reset.Mailer.Send(ctx, m)
}

// ResetPassword sets newPassword for the user the token was issued to, and ends
// every session they have: UpdatePassword clears the refresh token hash. The
// token works once. Every token that does not work gets the same 400 (see
// consumeResetToken), and so does one whose account is gone. Then the user gets
// an email saying the password was changed, sent in the background.
//
// Access tokens issued before stay valid until they expire (JWT_ACCESS_TTL, 15
// minutes by default): the same trade-off as Logout.
func (s *Service) ResetPassword(ctx context.Context, token, newPassword string) error {
	// The token is used up first, so that two requests with one link cannot both
	// set a password. Should anything below fail, the user asks for a new link.
	userID, err := consumeResetToken(ctx, s.reset.Store, token)
	if err != nil {
		return err
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	u, err := s.users.UpdatePassword(ctx, db.UpdatePasswordParams{ID: userID, PasswordHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		// The account was deleted after the link went out.
		return invalidResetToken(errUserGone)
	}
	if err != nil {
		return fmt.Errorf("update password of user %d: %w", userID, err)
	}
	s.logger.InfoContext(ctx, "password reset", "user_id", u.ID, "request_id", response.RequestIDFrom(ctx))
	s.inBackground(ctx, "send password changed email", func(ctx context.Context) {
		s.sendPasswordChanged(ctx, u)
	})
	return nil
}

// sendPasswordChanged tells u that their password was changed. A failure is
// only logged: the password is changed either way.
func (s *Service) sendPasswordChanged(ctx context.Context, u db.User) {
	m, err := mail.PasswordChangedEmail(u.Email, u.Name)
	if err == nil {
		err = s.reset.Mailer.Send(ctx, m)
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "cannot send the password changed email",
			"user_id", u.ID, "request_id", response.RequestIDFrom(ctx), "error", err)
		observability.MailFailure(ctx, "send password changed email", err)
	}
}
