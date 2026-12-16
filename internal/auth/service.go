// Package auth signs users up and in with email and password, and keeps their
// session: a short-lived JWT access token sent in the Authorization header and a
// long-lived refresh token in an HttpOnly cookie.
//
// A user has one session at a time: users.refresh_token_hash holds one token,
// so signing in again revokes the previous refresh token.
package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
)

// UserRepository is the storage the service needs. *user.Repository implements it.
type UserRepository interface {
	Create(ctx context.Context, p db.CreateUserParams) (db.User, error)
	GetByID(ctx context.Context, id int64) (db.User, error)
	GetByEmail(ctx context.Context, email string) (db.User, error)
	SetRefreshTokenHash(ctx context.Context, id int64, hash *string) error
	RotateRefreshTokenHash(ctx context.Context, id int64, oldHash, newHash string) (db.User, error)
}

// PasswordHasher hashes and checks passwords. *BcryptHasher implements it.
type PasswordHasher interface {
	Hash(password string) (string, error)
	Compare(hash, password string) error
}

// Session is what a successful register, login or refresh returns.
type Session struct {
	User         db.User
	AccessToken  string
	RefreshToken string
}

type Service struct {
	users     UserRepository
	passwords PasswordHasher
	tokens    *TokenManager
}

func NewService(users UserRepository, passwords PasswordHasher, tokens *TokenManager) *Service {
	return &Service{users: users, passwords: passwords, tokens: tokens}
}

var (
	errNoPassword   = errors.New("account has no password, it signs in with Google")
	errTokenRevoked = errors.New("refresh token was already used, or the session ended")
)

// invalidCredentials is the one answer every failed login gets, so the client
// cannot tell an unknown email from a wrong password. cause only goes to the log.
func invalidCredentials(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid email or password", Err: cause}
}

func invalidRefreshToken(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid or expired refresh token", Err: cause}
}

// Register creates an account with email and password and signs it in.
// The email is stored as typed; uniqueness and login ignore letter case.
func (s *Service) Register(ctx context.Context, email, password, name string) (Session, error) {
	hash, err := s.passwords.Hash(password)
	if errors.Is(err, ErrPasswordTooLong) {
		return Session{}, response.BadRequest("Password must be at most 72 bytes")
	}
	if err != nil {
		return Session{}, err
	}

	u, err := s.users.Create(ctx, db.CreateUserParams{
		Email:        strings.TrimSpace(email),
		Name:         strings.TrimSpace(name),
		PasswordHash: &hash,
	})
	if errors.Is(err, user.ErrEmailTaken) {
		return Session{}, response.Conflict("Email is already registered")
	}
	if err != nil {
		return Session{}, err
	}
	return s.startSession(ctx, u)
}

// Login checks email and password and starts a new session.
func (s *Service) Login(ctx context.Context, email, password string) (Session, error) {
	u, err := s.users.GetByEmail(ctx, strings.TrimSpace(email))
	if errors.Is(err, user.ErrNotFound) {
		return Session{}, invalidCredentials(err)
	}
	if err != nil {
		return Session{}, err
	}
	if u.PasswordHash == nil {
		return Session{}, invalidCredentials(errNoPassword)
	}
	if err := s.passwords.Compare(*u.PasswordHash, password); err != nil {
		return Session{}, invalidCredentials(err)
	}
	return s.startSession(ctx, u)
}

// Refresh trades a refresh token for a new session. Each refresh token works
// once: it is replaced by the new one, and logout or a newer login revoke it too.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (Session, error) {
	userID, err := s.tokens.ParseRefreshToken(refreshToken)
	if err != nil {
		return Session{}, invalidRefreshToken(err)
	}
	access, refresh, err := s.newTokens(userID)
	if err != nil {
		return Session{}, err
	}

	u, err := s.users.RotateRefreshTokenHash(ctx, userID, hashToken(refreshToken), hashToken(refresh))
	if errors.Is(err, user.ErrNotFound) {
		return Session{}, invalidRefreshToken(errTokenRevoked)
	}
	if err != nil {
		return Session{}, err
	}
	return Session{User: u, AccessToken: access, RefreshToken: refresh}, nil
}

// Logout ends the session of the user refreshToken was issued to. A missing,
// invalid or expired token is not an error: there is no session to end.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	userID, err := s.tokens.ParseRefreshToken(refreshToken)
	if err != nil {
		return nil
	}
	return s.users.SetRefreshTokenHash(ctx, userID, nil)
}

// CurrentUser returns the user an access token was issued to.
func (s *Service) CurrentUser(ctx context.Context, userID int64) (db.User, error) {
	u, err := s.users.GetByID(ctx, userID)
	if errors.Is(err, user.ErrNotFound) {
		return db.User{}, response.Unauthorized("User no longer exists")
	}
	return u, err
}

// startSession issues a token pair and stores the refresh token's hash,
// which replaces (and so revokes) the user's previous session.
func (s *Service) startSession(ctx context.Context, u db.User) (Session, error) {
	access, refresh, err := s.newTokens(u.ID)
	if err != nil {
		return Session{}, err
	}
	hash := hashToken(refresh)
	if err := s.users.SetRefreshTokenHash(ctx, u.ID, &hash); err != nil {
		return Session{}, err
	}
	return Session{User: u, AccessToken: access, RefreshToken: refresh}, nil
}

func (s *Service) newTokens(userID int64) (access, refresh string, err error) {
	if access, err = s.tokens.NewAccessToken(userID); err != nil {
		return "", "", err
	}
	if refresh, err = s.tokens.NewRefreshToken(userID); err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

// hashToken is what the database stores instead of the refresh token, so a
// leaked database holds no usable sessions. Unlike a password the token is long
// and random, so plain SHA-256 is enough (bcrypt would also only read 72 bytes of it).
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
