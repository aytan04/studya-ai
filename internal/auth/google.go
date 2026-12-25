package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// Google sign-in: the frontend signs the user in with Google and sends the
// OAuth access token it got. HTTPGoogleVerifier asks Google whether the token
// was made for this app, and whose it is; LoginWithGoogle signs that person in,
// to their account here, which it links or creates as needed.

// ErrInvalidGoogleToken means a Google access token signs no one in: Google
// refused it, it expired, or it was made for another app.
var ErrInvalidGoogleToken = errors.New("invalid google access token")

// ErrGoogleUnavailable means Google could not say: the network failed, or
// Google answered with an error of its own.
var ErrGoogleUnavailable = errors.New("google is unavailable")

// GoogleUser is whose a Google access token is. Sub is the Google account's id,
// which never changes; the email can.
type GoogleUser struct {
	Sub, Email, Name string
	EmailVerified    bool
}

// GoogleVerifier checks Google access tokens. It is an interface so tests can
// pass a fake.
type GoogleVerifier interface {
	// Verify returns whose accessToken is. Its error wraps
	// ErrInvalidGoogleToken or ErrGoogleUnavailable.
	Verify(ctx context.Context, accessToken string) (GoogleUser, error)
}

const (
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo" //nolint:gosec // G101: a URL whose name has "Token" in it, not a secret
	googleUserInfoURL  = "https://www.googleapis.com/oauth2/v3/userinfo"
)

// maxGoogleAnswer is more than tokeninfo or userinfo ever sends.
const maxGoogleAnswer = 1 << 20

// HTTPGoogleVerifier asks Google's tokeninfo endpoint which app a token was
// made for, then its userinfo endpoint whose it is.
type HTTPGoogleVerifier struct {
	clientID     string
	client       *http.Client
	tokenInfoURL string // tests point both at a fake Google
	userInfoURL  string
}

var _ GoogleVerifier = (*HTTPGoogleVerifier)(nil)

// NewHTTPGoogleVerifier accepts tokens made for clientID, GOOGLE_CLIENT_ID.
// Tests can replace v.tokenInfoURL and v.userInfoURL.
func NewHTTPGoogleVerifier(clientID string) *HTTPGoogleVerifier {
	return &HTTPGoogleVerifier{
		clientID:     clientID,
		client:       &http.Client{Timeout: 10 * time.Second},
		tokenInfoURL: googleTokenInfoURL,
		userInfoURL:  googleUserInfoURL,
	}
}

// googleTokenInfo is the part of tokeninfo's answer Verify reads. Google sends
// every value there as a string, expires_in and email_verified included.
type googleTokenInfo struct {
	Aud       string    `json:"aud"`
	Azp       string    `json:"azp"`
	Sub       string    `json:"sub"`
	ExpiresIn googleInt `json:"expires_in"`
}

// googleUserInfo is the part of userinfo's answer Verify reads.
type googleUserInfo struct {
	Sub           string     `json:"sub"`
	Email         string     `json:"email"`
	EmailVerified googleBool `json:"email_verified"`
	Name          string     `json:"name"`
}

// Verify checks accessToken in two steps. tokeninfo says which app the token
// was made for ("aud", or "azp" when aud is empty) and how long it has left:
// without that check, a token any other app got from Google could sign its user
// in here. userinfo then says whose it is, and must name the same account
// ("sub"). No error holds the token.
func (v *HTTPGoogleVerifier) Verify(ctx context.Context, accessToken string) (GoogleUser, error) {
	if v.clientID == "" {
		// No token could pass the aud check, and the user would be told it is theirs.
		return GoogleUser{}, fmt.Errorf("%w: GOOGLE_CLIENT_ID is not set", ErrGoogleUnavailable)
	}

	var info googleTokenInfo
	if err := v.get(ctx, "tokeninfo", v.tokenInfoURL+"?access_token="+url.QueryEscape(accessToken), "", &info); err != nil {
		return GoogleUser{}, err
	}
	aud := info.Aud
	if aud == "" {
		aud = info.Azp
	}
	if aud != v.clientID {
		return GoogleUser{}, fmt.Errorf("%w: made for another app (%q)", ErrInvalidGoogleToken, aud)
	}
	if info.ExpiresIn <= 0 {
		return GoogleUser{}, fmt.Errorf("%w: expired", ErrInvalidGoogleToken)
	}

	var user googleUserInfo
	if err := v.get(ctx, "userinfo", v.userInfoURL, accessToken, &user); err != nil {
		return GoogleUser{}, err
	}
	if user.Sub == "" || user.Sub != info.Sub {
		return GoogleUser{}, fmt.Errorf("%w: userinfo and tokeninfo name different accounts", ErrInvalidGoogleToken)
	}
	if user.Email == "" {
		return GoogleUser{}, fmt.Errorf("%w: no email: the token lacks the email scope", ErrInvalidGoogleToken)
	}
	return GoogleUser{Sub: user.Sub, Email: user.Email, Name: user.Name, EmailVerified: bool(user.EmailVerified)}, nil
}

// get asks Google's endpoint at rawURL, with bearer as the access token unless
// it is empty, and decodes the JSON answer into dst. Only a 200 says yes. A 5xx
// or 429, an answer that is not JSON, or no answer at all means Google is
// unavailable; any other status refuses the token.
func (v *HTTPGoogleVerifier) get(ctx context.Context, endpoint, rawURL, bearer string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		// Not err itself: it quotes the URL, and tokeninfo's holds the token.
		return fmt.Errorf("%w: %s: cannot build the request", ErrGoogleUnavailable, endpoint)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := v.client.Do(req)
	if err != nil {
		// A *url.Error quotes the URL too: keep only its cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("%w: %s: %w", ErrGoogleUnavailable, endpoint, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s answered %s", ErrGoogleUnavailable, endpoint, resp.Status)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: %s answered %s", ErrInvalidGoogleToken, endpoint, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxGoogleAnswer)).Decode(dst); err != nil {
		return fmt.Errorf("%w: %s: decode the answer: %w", ErrGoogleUnavailable, endpoint, err)
	}
	return nil
}

// googleBool reads email_verified, which tokeninfo sends as the string "true"
// and userinfo as a JSON boolean. Only true and "true" are true: anything else,
// a missing value included, counts as not verified.
type googleBool bool

func (b *googleBool) UnmarshalJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*b = googleBool(v == true || v == "true")
	return nil
}

// googleInt reads a number Google sends as a JSON number or as a string
// holding one, as tokeninfo does expires_in. Anything else is 0.
type googleInt int64

func (n *googleInt) UnmarshalJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case float64:
		*n = googleInt(v)
	case string:
		i, _ := strconv.ParseInt(v, 10, 64)
		*n = googleInt(i)
	default:
		*n = 0
	}
	return nil
}

// LoginWithGoogle signs in the person a Google access token is for, once
// Verify has checked it, provided Google has verified their email. Their
// account here is, in this order: the one already signed in with that Google
// account; the one with their email, which gets the Google account linked to
// it; or a new one.
func (s *Service) LoginWithGoogle(ctx context.Context, accessToken string) (AuthResponse, error) {
	g, err := s.google.Verify(ctx, accessToken)
	switch {
	case errors.Is(err, ErrInvalidGoogleToken):
		return AuthResponse{}, &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid Google token", Err: err}
	case errors.Is(err, ErrGoogleUnavailable):
		return AuthResponse{}, &response.AppError{Status: http.StatusBadGateway, Message: "Google sign-in is unavailable, try again later", Err: err}
	case err != nil:
		return AuthResponse{}, fmt.Errorf("verify google token: %w", err)
	}
	if !g.EmailVerified {
		// Anyone can put an email they do not own on a Google account. Until Google
		// has verified it, it must not sign in to, or link with, an account here.
		return AuthResponse{}, response.Unauthorized("Google email is not verified")
	}
	u, err := s.googleAccount(ctx, g)
	if err != nil {
		return AuthResponse{}, err
	}
	s.logger.InfoContext(ctx, "user signed in with google", "user_id", u.ID)
	return s.issueAndStore(ctx, u)
}

// googleAccount finds, links or creates the account g signs in to.
func (s *Service) googleAccount(ctx context.Context, g GoogleUser) (db.User, error) {
	u, err := s.users.GetUserByGoogleID(ctx, g.Sub)
	if err == nil {
		return u, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, fmt.Errorf("get user by google id: %w", err)
	}

	email := normalizeEmail(g.Email)
	u, err = s.users.GetUserByEmail(ctx, email)
	if err == nil {
		return s.linkGoogleAccount(ctx, u, g.Sub)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, fmt.Errorf("get user by email: %w", err)
	}

	u, err = s.users.CreateGoogleUser(ctx, db.CreateGoogleUserParams{Email: email, Name: googleName(g.Name, email), GoogleID: g.Sub})
	if isUniqueViolation(err) {
		// Another request made the account since the lookups above: most likely
		// the same sign-in, sent twice. Look it up by email once more, only once.
		u, err = s.users.GetUserByEmail(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			// Then the duplicate was the Google id, which another account got in the
			// meantime. Not wrapped: pgx.ErrNoRows would make the answer a 404.
			return db.User{}, errors.New("google sign-up refused as a duplicate, but no account has its email")
		}
		if err != nil {
			return db.User{}, fmt.Errorf("get user by email: %w", err)
		}
		return s.linkGoogleAccount(ctx, u, g.Sub)
	}
	if err != nil {
		return db.User{}, fmt.Errorf("create google user: %w", err)
	}
	s.logger.InfoContext(ctx, "user registered with google", "user_id", u.ID)
	return u, nil
}

// linkGoogleAccount signs the Google account sub in to u, the account with its
// email. An account without a Google account gets this one linked. One linked
// to sub already, by a request at the same time, signs in. One linked to
// another Google account is refused.
func (s *Service) linkGoogleAccount(ctx context.Context, u db.User, sub string) (db.User, error) {
	if u.GoogleID != nil {
		if *u.GoogleID == sub {
			return u, nil
		}
		return db.User{}, response.Conflict("This email is linked to another Google account")
	}
	linked, err := s.users.LinkGoogleAccount(ctx, db.LinkGoogleAccountParams{ID: u.ID, GoogleID: sub})
	if err != nil {
		return db.User{}, fmt.Errorf("link google account to user %d: %w", u.ID, err)
	}
	s.logger.InfoContext(ctx, "google account linked", "user_id", u.ID)
	return linked, nil
}

// googleName is the name a new account gets: the Google account's, or else the
// part of the email before the "@".
func googleName(name, email string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	local, _, _ := strings.Cut(email, "@")
	return local
}

// isUniqueViolation reports whether err is Postgres refusing a duplicate
// (unique_violation, 23505).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
