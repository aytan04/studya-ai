package auth

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

const refreshCookieName = "refresh_token"

// CookieConfig shapes the cookie that carries the refresh token. The cookie is
// HttpOnly (page scripts cannot read it), SameSite=Strict, and only sent to
// the auth routes: RegisterRoutes sets its path.
type CookieConfig struct {
	Domain string        // empty: only the API's own host gets it
	Secure bool          // HTTPS only; true in production
	MaxAge time.Duration // the refresh token TTL
}

// Handler serves the auth endpoints. Mount it with RegisterRoutes.
type Handler struct {
	svc        *Service
	cookie     CookieConfig
	cookiePath string // the auth routes' prefix, set by RegisterRoutes
}

func NewHandler(svc *Service, cookie CookieConfig) *Handler {
	return &Handler{svc: svc, cookie: cookie}
}

// Register handles POST /auth/register.
//
//	@Summary		Create an account
//	@Description	Creates an account with email and password and signs it in. The refresh token is not in the body: it comes in the HttpOnly refresh_token cookie.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RegisterRequest	true	"The new account"
//	@Success		201		{object}	response.Envelope{data=AuthResponse}
//	@Header			201		{string}	Set-Cookie	"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		409		{object}	response.Failure	"Email is already registered"
//	@Failure		500		{object}	response.Failure
//	@Router			/auth/register [post]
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
	h.setRefreshCookie(c, resp.Tokens.RefreshToken)
	response.Created(c, resp)
}

// Login handles POST /auth/login.
//
//	@Summary		Sign in
//	@Description	Checks email and password and starts a new session, which ends the previous one. Every failed sign-in gets the same 401, so it does not tell whether an email has an account. The refresh token comes in the HttpOnly refresh_token cookie.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest	true	"Email and password"
//	@Success		200		{object}	response.Envelope{data=AuthResponse}
//	@Header			200		{string}	Set-Cookie	"refresh_token (HttpOnly)"
//	@Failure		400		{object}	response.Failure	"Validation failed, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Invalid email or password"
//	@Failure		500		{object}	response.Failure
//	@Router			/auth/login [post]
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
	h.setRefreshCookie(c, resp.Tokens.RefreshToken)
	response.OK(c, resp)
}

// Refresh handles POST /auth/refresh: refresh cookie in,
// new access token and new refresh cookie out.
//
//	@Summary		Get a new access token
//	@Description	Trades the refresh_token cookie for a new access token and a new cookie. Each refresh token works once.
//	@Tags			auth
//	@Produce		json
//	@Success		200	{object}	response.Envelope{data=AuthResponse}
//	@Header			200	{string}	Set-Cookie	"refresh_token (HttpOnly)"
//	@Failure		401	{object}	response.Failure	"The cookie is missing, invalid, expired or already used"
//	@Failure		500	{object}	response.Failure
//	@Router			/auth/refresh [post]
func (h *Handler) Refresh(c *gin.Context) {
	token, err := c.Cookie(refreshCookieName)
	if err != nil {
		response.Error(c, response.Unauthorized("Refresh token is missing"))
		return
	}
	resp, err := h.svc.Refresh(c.Request.Context(), token)
	if err != nil {
		response.Error(c, err)
		return
	}
	h.setRefreshCookie(c, resp.Tokens.RefreshToken)
	response.OK(c, resp)
}

// Logout handles POST /auth/logout. It ends the session and deletes the cookie,
// and succeeds without a valid cookie too, so a client can always call it.
//
//	@Summary		Sign out
//	@Description	Ends the session and deletes the refresh_token cookie. Succeeds without a valid cookie too.
//	@Tags			auth
//	@Produce		json
//	@Success		200	{object}	response.Envelope
//	@Failure		500	{object}	response.Failure
//	@Router			/auth/logout [post]
func (h *Handler) Logout(c *gin.Context) {
	token, _ := c.Cookie(refreshCookieName)
	h.setRefreshCookie(c, "")
	if err := h.svc.Logout(c.Request.Context(), token); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, nil)
}

// Me handles GET /auth/me. It must run behind RequireAuth.
//
//	@Summary	Get the signed-in user
//	@Tags		auth
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=UserResponse}
//	@Failure	401	{object}	response.Failure	"Missing, invalid or expired access token, or the user no longer exists"
//	@Failure	500	{object}	response.Failure
//	@Router		/auth/me [get]
func (h *Handler) Me(c *gin.Context) {
	u, err := h.svc.CurrentUser(c.Request.Context(), UserID(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, u)
}

// setRefreshCookie puts token in the refresh cookie. An empty token deletes the cookie.
func (h *Handler) setRefreshCookie(c *gin.Context, token string) {
	maxAge := int(h.cookie.MaxAge.Seconds())
	if token == "" {
		maxAge = -1 // sent as Max-Age=0: the browser drops the cookie now
	}
	c.SetCookieData(&http.Cookie{
		Name:     refreshCookieName,
		Value:    token,
		Path:     h.cookiePath,
		Domain:   h.cookie.Domain,
		MaxAge:   maxAge,
		Secure:   h.cookie.Secure,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}
