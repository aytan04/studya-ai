package auth

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the auth endpoints. Mount it with RegisterRoutes.
type Handler struct {
	svc        *Service
	cfg        *config.Config // shapes the refresh cookie (see setRefreshCookie)
	cookiePath string         // the auth routes' prefix, set by RegisterRoutes
}

func NewHandler(svc *Service, cfg *config.Config) *Handler {
	return &Handler{svc: svc, cfg: cfg}
}

// Register handles POST /auth/register.
//
//	@Summary		Create an account
//	@Description	Creates an account with email and password and signs it in. The refresh token comes in the HttpOnly refresh_token cookie, and in the body for clients without cookies.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RegisterRequest	true	"The new account"
//	@Success		201		{object}	response.Envelope{data=AuthResponse}
//	@Header			201		{string}	Set-Cookie			"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		409		{object}	response.Failure	"Email is already registered"
//	@Failure		500		{object}	response.Failure
//	@Router			/api/v1/auth/register [post]
func (h *Handler) Register(c *gin.Context) {
	var req RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	resp, err := h.svc.Register(c.Request.Context(), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	setRefreshCookie(c.Writer, h.cfg, h.cookiePath, resp.Tokens.RefreshToken, resp.Tokens.RefreshExpiresAt)
	response.Created(c, resp)
}

// Login handles POST /auth/login.
//
//	@Summary		Sign in
//	@Description	Checks email and password and starts a new session, which ends the previous one. Every failed sign-in gets the same 401, so it does not tell whether an email has an account. The refresh token comes in the HttpOnly refresh_token cookie, and in the body for clients without cookies.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest	true	"Email and password"
//	@Success		200		{object}	response.Envelope{data=AuthResponse}
//	@Header			200		{string}	Set-Cookie			"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Invalid email or password"
//	@Failure		500		{object}	response.Failure
//	@Router			/api/v1/auth/login [post]
func (h *Handler) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	resp, err := h.svc.Login(c.Request.Context(), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	setRefreshCookie(c.Writer, h.cfg, h.cookiePath, resp.Tokens.RefreshToken, resp.Tokens.RefreshExpiresAt)
	response.OK(c, resp)
}

// LoginWithGoogle handles POST /auth/google.
//
//	@Summary		Sign in with Google
//	@Description	Signs in with a Google OAuth access token that the frontend got for this app (GOOGLE_CLIENT_ID): a token made for another app is refused, and so is a Google account whose email Google has not verified. It signs in to the account linked to that Google account, or else links the Google account to the account with the same email, or else creates an account. Starts a new session, which ends the previous one. The refresh token comes in the HttpOnly refresh_token cookie, and in the body for clients without cookies.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		GoogleLoginRequest	true	"The Google access token"
//	@Success		200		{object}	response.Envelope{data=AuthResponse}
//	@Header			200		{string}	Set-Cookie			"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Invalid Google token, or the Google email is not verified"
//	@Failure		409		{object}	response.Failure	"This email is linked to another Google account"
//	@Failure		500		{object}	response.Failure
//	@Failure		502		{object}	response.Failure	"Google cannot be reached, or GOOGLE_CLIENT_ID is not set"
//	@Router			/api/v1/auth/google [post]
func (h *Handler) LoginWithGoogle(c *gin.Context) {
	var req GoogleLoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	resp, err := h.svc.LoginWithGoogle(c.Request.Context(), req.AccessToken)
	if err != nil {
		response.Error(c, err)
		return
	}
	setRefreshCookie(c.Writer, h.cfg, h.cookiePath, resp.Tokens.RefreshToken, resp.Tokens.RefreshExpiresAt)
	response.OK(c, resp)
}

// Refresh handles POST /auth/refresh: refresh token in, new access token and
// new refresh cookie out. It needs no access token: that is what it hands out.
//
//	@Summary		Get a new access token
//	@Description	Trades the refresh token for a new access token and a new refresh_token cookie. The token comes from the cookie or, for a client without cookies, from the body. Each refresh token works once.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RefreshRequest	false	"Only read when there is no refresh_token cookie"
//	@Success		200		{object}	response.Envelope{data=AuthResponse}
//	@Header			200		{string}	Set-Cookie			"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"No cookie, and the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"The token is missing, invalid, expired or already used"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/auth/refresh [post]
func (h *Handler) Refresh(c *gin.Context) {
	token, err := refreshTokenFrom(c)
	if err != nil {
		response.Error(c, err)
		return
	}
	resp, err := h.svc.Refresh(c.Request.Context(), token)
	if err != nil {
		if refreshCookieIsDead(err) {
			clearRefreshCookie(c.Writer, h.cfg, h.cookiePath)
		}
		response.Error(c, err)
		return
	}
	setRefreshCookie(c.Writer, h.cfg, h.cookiePath, resp.Tokens.RefreshToken, resp.Tokens.RefreshExpiresAt)
	response.OK(c, resp)
}

// Logout handles POST /auth/logout. It must run behind RequireAuth. It ends the
// session and deletes the cookie, with or without a refresh token.
//
//	@Summary		Sign out
//	@Description	Revokes the access token and the refresh token, ends the session and deletes the refresh_token cookie. The refresh token comes from the cookie or, for a client without cookies, from the body, and may be missing. Answers data.message "Logged out". The user's other devices keep their access token until it expires.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		RefreshRequest	false	"Only read when there is no refresh_token cookie"
//	@Success		200		{object}	response.Envelope{data=response.Message}
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down: the session ended, but the tokens could not be revoked"
//	@Router			/api/v1/auth/logout [post]
func (h *Handler) Logout(c *gin.Context) {
	p := MustCurrentUser(c)
	// A body that is not JSON only means there is no refresh token to revoke:
	// it is no reason to fail the logout.
	token, _ := refreshTokenFrom(c)
	// Deleted even if the logout fails below: the user asked to sign out.
	clearRefreshCookie(c.Writer, h.cfg, h.cookiePath)
	if err := h.svc.Logout(c.Request.Context(), p, token); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "Logged out"})
}

// refreshTokenFrom returns the refresh token a request carries: the cookie's or,
// for a client without cookies, the body's (see RefreshRequest). The body is
// only read without a cookie, and may be empty: that is a missing token, which
// the service answers with 401, not a 400 "Request body is empty".
func refreshTokenFrom(c *gin.Context) (string, error) {
	if token, err := c.Cookie(refreshCookieName); err == nil && token != "" {
		return token, nil
	}
	var req RefreshRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return req.RefreshToken, nil
}

// refreshCookieIsDead reports whether a failed refresh should delete the
// refresh cookie too. It should after a 401, but not when another request with
// the same token won the swap (ErrRefreshTokenChanged): the session lives on,
// that request's response may have set a newer cookie already, and deleting it
// would sign out every tab. A 503 or 500 says nothing about the token.
func refreshCookieIsDead(err error) bool {
	if response.FromError(err).Status != http.StatusUnauthorized {
		return false
	}
	return !errors.Is(err, ErrRefreshTokenChanged)
}

// Me handles GET /auth/me. It must run behind RequireAuth.
//
//	@Summary		Get the signed-in user
//	@Description	The account of the access token's user, as the database has it now.
//	@Tags			auth
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=user.Response}
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token, or the user no longer exists"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/auth/me [get]
func (h *Handler) Me(c *gin.Context) {
	u, err := h.svc.CurrentUser(c.Request.Context(), MustCurrentUser(c).UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, u)
}

// forgotPasswordMessage is the answer to every valid forgot-password request,
// so the answer does not tell whether the email has an account.
const forgotPasswordMessage = "If an account with that email exists, we sent a reset link." //nolint:gosec // G101: a message whose name has "Password" in it, not a secret

// ForgotPassword handles POST /auth/forgot-password.
//
//	@Summary		Ask for a password reset link
//	@Description	Emails a link to reset the password, if an account has this email. The link works once, for PASSWORD_RESET_TTL (30 minutes by default). The answer is the same either way, and comes as fast, so it does not tell whether the email has an account: data.message "If an account with that email exists, we sent a reset link.". An account that signs in with Google only can add a password this way.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		ForgotPasswordRequest	true	"The account's email"
//	@Success		200		{object}	response.Envelope{data=response.Message}
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, or more than 3 in 15 minutes: see Retry-After"
//	@Failure		500		{object}	response.Failure
//	@Router			/api/v1/auth/forgot-password [post]
func (h *Handler) ForgotPassword(c *gin.Context) {
	var req ForgotPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ForgotPassword(c.Request.Context(), req.Email); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: forgotPasswordMessage})
}

// ResetPassword handles POST /auth/reset-password. The new password ends every
// session, so it deletes the refresh cookie too.
//
//	@Summary		Set a new password
//	@Description	Sets newPassword for the account the token, from the emailed link, was issued to. The token works once. Every session ends and the refresh_token cookie is deleted: answers data.message "Password updated. Please log in again.". Access tokens issued before stay valid until they expire. The account gets an email saying its password was changed.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		ResetPasswordRequest	true	"The token from the link, and the new password"
//	@Success		200		{object}	response.Envelope{data=response.Message}
//	@Failure		400		{object}	response.Failure	"Validation failed, the body is not valid JSON, or the token is invalid, expired or used"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked"
//	@Router			/api/v1/auth/reset-password [post]
func (h *Handler) ResetPassword(c *gin.Context) {
	var req ResetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ResetPassword(c.Request.Context(), req.Token, req.NewPassword); err != nil {
		response.Error(c, err)
		return
	}
	clearRefreshCookie(c.Writer, h.cfg, h.cookiePath)
	response.OK(c, response.Message{Message: "Password updated. Please log in again."})
}
