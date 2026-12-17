// Package auth signs users up and in with email and password, and keeps their
// session: a short-lived JWT access token sent in the Authorization header and a
// long-lived refresh token in an HttpOnly cookie.
//
// A user has one session at a time: users.refresh_token_hash holds one token,
// so signing in again revokes the previous refresh token.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// UserStore is the part of the sqlc queries the service uses, so tests can pass
// a fake. A missing row comes back as pgx.ErrNoRows.
type UserStore interface {
	EmailExists(ctx context.Context, email string) (bool, error)
	CreateUser(ctx context.Context, arg db.CreateUserParams) (db.User, error)
	GetUserByEmail(ctx context.Context, email string) (db.User, error)
	GetUserByID(ctx context.Context, id int64) (db.User, error)
	SetRefreshTokenHash(ctx context.Context, arg db.SetRefreshTokenHashParams) error
	RotateRefreshTokenHash(ctx context.Context, arg db.RotateRefreshTokenHashParams) (db.User, error)
}

var _ UserStore = (*db.Queries)(nil)

type Service struct {
	users  UserStore
	tokens *TokenManager
	logger *slog.Logger
}

func NewService(users UserStore, tokens *TokenManager, logger *slog.Logger) *Service {
	// Make the dummy hash now, so the first login with an unknown email does not
	// also pay for creating it and take longer than a wrong password.
	dummyHash()
	return &Service{users: users, tokens: tokens, logger: logger}
}

var (
	errUnknownEmail  = errors.New("no account has this email")
	errNoPassword    = errors.New("account has no password, it signs in with Google")
	errWrongPassword = errors.New("wrong password")
	errUserGone      = errors.New("the token's user no longer exists")
	errTokenRevoked  = errors.New("refresh token was already used, or the session ended")
)

// invalidCredentials is the one answer every failed login gets, so the client
// cannot tell an unknown email from a wrong password. cause only goes to the log.
func invalidCredentials(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid email or password", Err: cause}
}

func invalidRefreshToken(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid or expired refresh token", Err: cause}
}

// normalizeEmail is how emails are stored and looked up: trimmed, in lower case.
func normalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// Register creates an account with email and password and signs it in.
func (s *Service) Register(ctx context.Context, req RegisterRequest) (AuthResponse, error) {
	email, name := normalizeEmail(req.Email), strings.TrimSpace(req.Name)

	exists, err := s.users.EmailExists(ctx, email)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("check email: %w", err)
	}
	if exists {
		return AuthResponse{}, response.Conflict("Email is already registered")
	}
	hash, err := HashPassword(req.Password)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("hash password: %w", err)
	}
	u, err := s.users.CreateUser(ctx, db.CreateUserParams{Email: email, Name: name, PasswordHash: &hash})
	if err != nil {
		// Two registrations can both pass EmailExists. The unique index then
		// refuses the second (23505), which response.FromError turns into 409.
		return AuthResponse{}, fmt.Errorf("create user: %w", err)
	}
	s.logger.InfoContext(ctx, "user registered", "user_id", u.ID)
	return s.issueAndStore(ctx, u)
}

// Login checks email and password and signs the user in. Every failure gets the
// same answer and takes about as long as a wrong password (see
// fakeCheckPassword), so neither tells whether an email has an account.
func (s *Service) Login(ctx context.Context, req LoginRequest) (AuthResponse, error) {
	u, err := s.users.GetUserByEmail(ctx, normalizeEmail(req.Email))
	if errors.Is(err, pgx.ErrNoRows) {
		fakeCheckPassword(req.Password)
		return AuthResponse{}, invalidCredentials(errUnknownEmail)
	}
	if err != nil {
		return AuthResponse{}, fmt.Errorf("get user by email: %w", err)
	}
	if u.PasswordHash == nil {
		fakeCheckPassword(req.Password)
		return AuthResponse{}, invalidCredentials(errNoPassword)
	}
	ok, err := CheckPassword(req.Password, *u.PasswordHash)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("check password of user %d: %w", u.ID, err)
	}
	if !ok {
		return AuthResponse{}, invalidCredentials(errWrongPassword)
	}
	s.logger.InfoContext(ctx, "user signed in", "user_id", u.ID)
	return s.issueAndStore(ctx, u)
}

// Refresh trades a refresh token for a new pair. Each refresh token works once:
// it is replaced by the new one, and logout or a newer login revoke it too.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (AuthResponse, error) {
	userID, err := s.tokens.parseUserID(refreshToken, TokenRefresh)
	if err != nil {
		return AuthResponse{}, invalidRefreshToken(err)
	}
	u, err := s.users.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthResponse{}, invalidRefreshToken(errUserGone)
	}
	if err != nil {
		return AuthResponse{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	if u.RefreshTokenHash == nil {
		return AuthResponse{}, invalidRefreshToken(errTokenRevoked)
	}
	storedHash := *u.RefreshTokenHash
	ok, err := CheckToken(refreshToken, storedHash)
	if err != nil {
		// Not an argon2id hash, like the SHA-256 ones stored before. Unlike a bad
		// password hash this needs no fixing: signing in again replaces it.
		return AuthResponse{}, invalidRefreshToken(err)
	}
	if !ok {
		return AuthResponse{}, invalidRefreshToken(errTokenRevoked)
	}

	pair, err := s.tokens.Issue(userID)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("issue tokens: %w", err)
	}
	newHash, err := HashToken(pair.RefreshToken)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("hash refresh token: %w", err)
	}
	// The swap only happens while the checked hash is still stored: of two
	// requests racing with the same token, only the first gets a new pair.
	u, err = s.users.RotateRefreshTokenHash(ctx, db.RotateRefreshTokenHashParams{ID: userID, OldHash: storedHash, NewHash: newHash})
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthResponse{}, invalidRefreshToken(errTokenRevoked)
	}
	if err != nil {
		return AuthResponse{}, fmt.Errorf("rotate refresh token of user %d: %w", userID, err)
	}
	return AuthResponse{User: toUserResponse(u), Tokens: pair}, nil
}

// Logout ends the session of the user refreshToken was issued to. A missing,
// invalid or expired token is not an error: there is no session to end.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	userID, err := s.tokens.parseUserID(refreshToken, TokenRefresh)
	if err != nil {
		return nil
	}
	err = s.users.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: userID, RefreshTokenHash: nil})
	if err != nil {
		return fmt.Errorf("end session of user %d: %w", userID, err)
	}
	return nil
}

// CurrentUser returns the user an access token was issued to.
func (s *Service) CurrentUser(ctx context.Context, userID int64) (UserResponse, error) {
	u, err := s.users.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserResponse{}, response.Unauthorized("User no longer exists")
	}
	if err != nil {
		return UserResponse{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	return toUserResponse(u), nil
}

// issueAndStore signs a new token pair for the user and stores the refresh
// token's hash in place of the previous one. There is one refresh token per
// user for now, like in Nextudy: signing in on a second device logs the first
// one out.
func (s *Service) issueAndStore(ctx context.Context, u db.User) (AuthResponse, error) {
	pair, err := s.tokens.Issue(u.ID)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("issue tokens: %w", err)
	}
	hash, err := HashToken(pair.RefreshToken)
	if err != nil {
		return AuthResponse{}, fmt.Errorf("hash refresh token: %w", err)
	}
	err = s.users.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: u.ID, RefreshTokenHash: &hash})
	if err != nil {
		return AuthResponse{}, fmt.Errorf("store refresh token of user %d: %w", u.ID, err)
	}
	return AuthResponse{User: toUserResponse(u), Tokens: pair}, nil
}
