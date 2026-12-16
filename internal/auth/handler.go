package auth

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

const refreshCookieName = "refresh_token"

// CookieConfig shapes the cookie that carries the refresh token.
// It is HttpOnly (page scripts cannot read it) and SameSite=Strict.
type CookieConfig struct {
	Path   string        // the auth routes' prefix, so no other request carries the cookie
	Domain string        // empty: only the API's own host gets it
	Secure bool          // HTTPS only; true in production
	MaxAge time.Duration // the refresh token TTL
}

// Handler serves the auth endpoints.
type Handler struct {
	service *Service
	cookie  CookieConfig
}

func NewHandler(service *Service, cookie CookieConfig) *Handler {
	return &Handler{service: service, cookie: cookie}
}

type registerRequest struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Password string `json:"password" binding:"required,min=8,max=72"`
	Name     string `json:"name" binding:"max=100"`
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

type userResponse struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// sessionResponse is the body of register, login and refresh.
// The refresh token is not in it: it only travels in the cookie.
type sessionResponse struct {
	User        userResponse `json:"user"`
	AccessToken string       `json:"accessToken"`
}

// Register handles POST /auth/register.
func (h *Handler) Register(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	session, err := h.service.Register(c.Request.Context(), req.Email, req.Password, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	h.setRefreshCookie(c, session.RefreshToken)
	response.Created(c, newSessionResponse(session))
}

// Login handles POST /auth/login.
func (h *Handler) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	session, err := h.service.Login(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		response.Error(c, err)
		return
	}
	h.setRefreshCookie(c, session.RefreshToken)
	response.OK(c, newSessionResponse(session))
}

// Refresh handles POST /auth/refresh: refresh cookie in,
// new access token and new refresh cookie out.
func (h *Handler) Refresh(c *gin.Context) {
	token, err := c.Cookie(refreshCookieName)
	if err != nil {
		response.Error(c, response.Unauthorized("Refresh token is missing"))
		return
	}
	session, err := h.service.Refresh(c.Request.Context(), token)
	if err != nil {
		response.Error(c, err)
		return
	}
	h.setRefreshCookie(c, session.RefreshToken)
	response.OK(c, newSessionResponse(session))
}

// Logout handles POST /auth/logout. It ends the session and deletes the cookie,
// and succeeds without a valid cookie too, so a client can always call it.
func (h *Handler) Logout(c *gin.Context) {
	token, _ := c.Cookie(refreshCookieName)
	h.setRefreshCookie(c, "")
	if err := h.service.Logout(c.Request.Context(), token); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, nil)
}

// Me handles GET /auth/me. It must run behind RequireAuth.
func (h *Handler) Me(c *gin.Context) {
	u, err := h.service.CurrentUser(c.Request.Context(), UserID(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, newUserResponse(u))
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
		Path:     h.cookie.Path,
		Domain:   h.cookie.Domain,
		MaxAge:   maxAge,
		Secure:   h.cookie.Secure,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// newUserResponse sends times in UTC, like the timestamp in error bodies.
func newUserResponse(u db.User) userResponse {
	return userResponse{ID: u.ID, Email: u.Email, Name: u.Name, CreatedAt: u.CreatedAt.UTC(), UpdatedAt: u.UpdatedAt.UTC()}
}

func newSessionResponse(s Session) sessionResponse {
	return sessionResponse{User: newUserResponse(s.User), AccessToken: s.AccessToken}
}
