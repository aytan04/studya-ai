// Package auth signs users up and in with email and password, and keeps their
// session: a short-lived JWT access token sent in the Authorization header and a
// long-lived refresh token in an HttpOnly cookie (and in the JSON body, for
// clients without cookies).
//
// A user has one session at a time: users.refresh_token_hash holds one token,
// so signing in again revokes the previous refresh token.
//
// Tokens retired before they expire, by logout or rotation, go on a Redis
// blocklist (see Blocklist). A refresh token that is valid but not the current
// one, retired or replaced by a newer login, counts as reused and ends the
// session: see Refresh.
//
// A forgotten password is reset through a link sent by email, which works
// once: see ForgotPassword and ResetPassword.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
)

// UserStore is the part of the sqlc queries the service uses, so tests can pass
// a fake. A missing row comes back as pgx.ErrNoRows.
type UserStore interface {
	EmailExists(ctx context.Context, email string) (bool, error)
	CreateUser(ctx context.Context, arg db.CreateUserParams) (db.User, error)
	GetUserByEmail(ctx context.Context, email string) (db.User, error)
	GetUserByID(ctx context.Context, id int64) (db.User, error)
	GetUserByGoogleID(ctx context.Context, googleID string) (db.User, error)
	CreateGoogleUser(ctx context.Context, arg db.CreateGoogleUserParams) (db.User, error)
	LinkGoogleAccount(ctx context.Context, arg db.LinkGoogleAccountParams) (db.User, error)
	SetRefreshTokenHash(ctx context.Context, arg db.SetRefreshTokenHashParams) error
	RotateRefreshTokenHash(ctx context.Context, arg db.RotateRefreshTokenHashParams) (int64, error)
	UpdatePassword(ctx context.Context, arg db.UpdatePasswordParams) (db.User, error)
}

var _ UserStore = (*db.Queries)(nil)

type Service struct {
	users     UserStore
	tokens    *TokenManager
	blocklist Blocklist
	reset     PasswordReset
	google    GoogleVerifier
	logger    *slog.Logger
	// runAsync runs work the response does not wait for, such as sending an
	// email: in a goroutine of its own, or on the server's background.Jobs
	// (see SetBackground). Tests replace it to run the work at once. See
	// inBackground.
	runAsync func(func())
}

func NewService(users UserStore, tokens *TokenManager, blocklist Blocklist, reset PasswordReset, google GoogleVerifier, logger *slog.Logger) *Service {
	// Make the dummy hash now, so the first login with an unknown email does not
	// also pay for creating it and take longer than a wrong password.
	dummyHash()
	// One slash before /reset-password, even if FRONTEND_URL ends in one.
	reset.FrontendURL = strings.TrimRight(reset.FrontendURL, "/")
	return &Service{
		users:     users,
		tokens:    tokens,
		blocklist: blocklist,
		reset:     reset,
		google:    google,
		logger:    logger,
		runAsync:  func(work func()) { go work() },
	}
}

// SetBackground makes the service start its background work, the emails, on
// jobs instead of in a bare goroutine. main gives one Jobs to every service
// and waits for it before the server stops, so an email that a request has
// just started still goes out. Call it before the service handles a request.
func (s *Service) SetBackground(jobs *background.Jobs) {
	s.runAsync = jobs.Run
}

// backgroundTimeout bounds the work inBackground runs.
const backgroundTimeout = 30 * time.Second

// inBackground runs job through s.runAsync. The request's ctx ends when the
// response is sent, so job gets one that keeps its values (the request id) but
// not its end, with 30 seconds of its own. A panic in job is logged, and
// reported to Sentry: no Recovery middleware is around it, and it would crash
// the server. name says in the log which job it was.
func (s *Service) inBackground(ctx context.Context, name string, job func(ctx context.Context)) {
	ctx = context.WithoutCancel(ctx)
	s.runAsync(func() {
		ctx, cancel := context.WithTimeout(ctx, backgroundTimeout)
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.ErrorContext(ctx, "panic recovered in background job",
					"job", name,
					"panic", rec,
					"request_id", response.RequestIDFrom(ctx),
					"stack", string(debug.Stack()),
				)
				observability.Panic(ctx, observability.ComponentEmail, rec)
			}
		}()
		job(ctx)
	})
}

var (
	errUnknownEmail  = errors.New("no account has this email")
	errNoPassword    = errors.New("account has no password, it signs in with Google")
	errWrongPassword = errors.New("wrong password")
	errUserGone      = errors.New("the token's user no longer exists")
	errNoSession     = errors.New("the user has no session: logged out, or it ended after reuse")
	errTokenReused   = errors.New("refresh token reuse: valid, but not the current one")
)

// ErrRefreshTokenChanged is why Refresh fails when the stored hash changed
// between checking the token and swapping in the new one: another refresh with
// the same token got there first, or the session ended meanwhile.
var ErrRefreshTokenChanged = errors.New("refresh token hash changed before it could be rotated")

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
// the new one's hash replaces its own, and it goes on the blocklist. Every
// refusal of a token the client did send gets the same 401, so the client
// cannot learn why.
func (s *Service) Refresh(ctx context.Context, rawRefresh string) (AuthResponse, error) {
	if rawRefresh == "" {
		return AuthResponse{}, response.Unauthorized("Refresh token missing")
	}
	claims, err := s.tokens.Parse(rawRefresh, TokenRefresh)
	if err != nil {
		return AuthResponse{}, invalidRefreshToken(err)
	}
	userID, err := UserIDFromClaims(claims)
	if err != nil {
		return AuthResponse{}, invalidRefreshToken(err)
	}
	revoked, err := s.blocklist.IsRevoked(ctx, claims.ID)
	if err != nil {
		return AuthResponse{}, blocklistDown(ctx, s.logger, userID, err)
	}
	if revoked {
		// Retired by a rotation or a logout, and here again: reuse, as below.
		return AuthResponse{}, s.endReusedSession(ctx, userID)
	}
	u, err := s.users.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthResponse{}, invalidRefreshToken(errUserGone)
	}
	if err != nil {
		return AuthResponse{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	if u.RefreshTokenHash == nil {
		return AuthResponse{}, invalidRefreshToken(errNoSession)
	}
	storedHash := *u.RefreshTokenHash
	ok, err := CheckToken(rawRefresh, storedHash)
	if err != nil {
		// Not an argon2id hash, like the SHA-256 ones stored before. Unlike a bad
		// password hash this needs no fixing: signing in again replaces it.
		return AuthResponse{}, invalidRefreshToken(err)
	}
	if !ok {
		return AuthResponse{}, s.endReusedSession(ctx, userID)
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
	rotated, err := s.users.RotateRefreshTokenHash(ctx, db.RotateRefreshTokenHashParams{ID: userID, OldHash: storedHash, NewHash: newHash})
	if err != nil {
		return AuthResponse{}, fmt.Errorf("rotate refresh token of user %d: %w", userID, err)
	}
	if rotated == 0 {
		return AuthResponse{}, invalidRefreshToken(ErrRefreshTokenChanged)
	}
	// Retire the used-up token: if it comes back, that is reuse, caught before
	// any hash is checked.
	if err := s.blocklist.Revoke(ctx, claims.ID, claims.ExpiresAt.Time); err != nil {
		// The new pair is stored already, so failing now would cost the client
		// its session. Without the entry the old token is still caught, by its hash.
		s.logger.ErrorContext(ctx, "cannot put the rotated refresh token on the blocklist",
			"user_id", userID, "request_id", response.RequestIDFrom(ctx), "error", err)
	}
	return AuthResponse{User: user.ToResponse(u), Tokens: pair}, nil
}

// endReusedSession answers a refresh token that is valid but not the current
// one: retired by a rotation or a logout, or replaced by a newer login. It was
// probably copied and used elsewhere, and there is no telling whether the thief
// or the owner holds the current token, so the session ends for both. A tab
// that refreshes with a token another tab has just rotated looks the same: the
// frontend should let one refresh run at a time.
func (s *Service) endReusedSession(ctx context.Context, userID int64) error {
	// The user id and request id say enough: the token itself is never logged.
	s.logger.WarnContext(ctx, "refresh token reuse detected, ending the session",
		"user_id", userID, "request_id", response.RequestIDFrom(ctx))
	err := s.users.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: userID, RefreshTokenHash: nil})
	if err != nil {
		return fmt.Errorf("end session of user %d after refresh token reuse: %w", userID, err)
	}
	return invalidRefreshToken(errTokenReused)
}

// Logout ends the session of the user p proves: it revokes the access token
// the request came with, clears the refresh token's hash, and revokes rawRefresh
// too if it is p's refresh token. A missing or invalid rawRefresh is ignored,
// and clearing an empty hash is fine, so logging out twice is too.
//
// The user's other devices keep a valid access token until it expires
// (JWT_ACCESS_TTL, 15 minutes by default): only this request's access token is
// known here. That is the accepted trade-off of short-lived JWTs.
func (s *Service) Logout(ctx context.Context, p Principal, rawRefresh string) error {
	// A blocklist error does not stop the logout: the rest is still done, and the
	// client gets 503 at the end, so it knows the logout did not fully work.
	blocklistErr := s.blocklist.Revoke(ctx, p.JTI, p.ExpiresAt)
	err := s.users.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: p.UserID, RefreshTokenHash: nil})
	if err != nil {
		return fmt.Errorf("end session of user %d: %w", p.UserID, err)
	}
	if claims, err := s.tokens.Parse(rawRefresh, TokenRefresh); err == nil {
		if userID, err := UserIDFromClaims(claims); err == nil && userID == p.UserID {
			blocklistErr = errors.Join(blocklistErr, s.blocklist.Revoke(ctx, claims.ID, claims.ExpiresAt.Time))
		}
	}
	if blocklistErr != nil {
		return blocklistDown(ctx, s.logger, p.UserID, blocklistErr)
	}
	return nil
}

// CurrentUser returns the user an access token was issued to.
func (s *Service) CurrentUser(ctx context.Context, userID int64) (user.Response, error) {
	u, err := s.users.GetUserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return user.Response{}, response.Unauthorized("User no longer exists")
	}
	if err != nil {
		return user.Response{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	return user.ToResponse(u), nil
}

// issueAndStore signs a new token pair for the user and stores the refresh
// token's hash in place of the previous one. There is one refresh token per
// user for now, like in Nextudy: signing in on a second device logs the first
// one out, and the first one's next refresh counts as reuse, which logs the
// second one out too (see endReusedSession).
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
	return AuthResponse{User: user.ToResponse(u), Tokens: pair}, nil
}
