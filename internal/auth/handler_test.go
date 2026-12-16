package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// newTestRouter mounts the handler the way server.NewRouter does, on a fake repository.
func newTestRouter() *gin.Engine {
	svc, _ := newTestService()
	h := NewHandler(svc, CookieConfig{Path: "/auth", MaxAge: time.Hour})

	r := gin.New()
	r.Use(middleware.ErrorHandler())
	g := r.Group("/auth")
	g.POST("/register", h.Register)
	g.POST("/login", h.Login)
	g.POST("/refresh", h.Refresh)
	g.POST("/logout", h.Logout)
	g.GET("/me", RequireAuth(svc.tokens), h.Me)
	return r
}

// serve sends one request through r. opts can add headers or cookies.
func serve(r http.Handler, method, path, body string, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func withBearer(token string) func(*http.Request) {
	return func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+token) }
}

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(req *http.Request) { req.AddCookie(c) }
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("got status %d, want %d: %s", rec.Code, status, rec.Body)
	}
}

// refreshCookie returns the refresh cookie the response set.
func refreshCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == refreshCookieName {
			return c
		}
	}
	t.Fatalf("no %s cookie in the response", refreshCookieName)
	return nil
}

// sessionBody is the JSON of a register, login or refresh response.
type sessionBody struct {
	Data struct {
		User struct {
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"user"`
		AccessToken string `json:"accessToken"`
	} `json:"data"`
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

func TestSessionFlow(t *testing.T) {
	r := newTestRouter()

	// Register: user and access token in the body, refresh token only in the cookie.
	rec := serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`)
	wantStatus(t, rec, http.StatusCreated)
	registered := decode[sessionBody](t, rec)
	if registered.Data.User.Email != "ann@example.com" || registered.Data.User.Name != "Ann" || registered.Data.AccessToken == "" {
		t.Fatalf("unexpected body: %s", rec.Body)
	}
	cookie := refreshCookie(t, rec)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/auth" || cookie.MaxAge != 3600 {
		t.Errorf("unexpected cookie attributes: %+v", cookie)
	}
	if body := rec.Body.String(); strings.Contains(body, cookie.Value) || strings.Contains(body, "$2a$") {
		t.Errorf("body leaks the refresh token or the password hash: %s", body)
	}

	// The access token opens /me.
	rec = serve(r, http.MethodGet, "/auth/me", "", withBearer(registered.Data.AccessToken))
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"email":"ann@example.com"`) {
		t.Errorf("unexpected /me body: %s", rec.Body)
	}

	// Login, with the email in another case, sets a new cookie.
	rec = serve(r, http.MethodPost, "/auth/login", `{"email":"ANN@example.com","password":"password123"}`)
	wantStatus(t, rec, http.StatusOK)
	loginCookie := refreshCookie(t, rec)

	// Refresh swaps the cookie for a new one, and the old one stops working.
	rec = serve(r, http.MethodPost, "/auth/refresh", "", withCookie(loginCookie))
	wantStatus(t, rec, http.StatusOK)
	if decode[sessionBody](t, rec).Data.AccessToken == "" {
		t.Errorf("refresh returned no access token: %s", rec.Body)
	}
	refreshed := refreshCookie(t, rec)
	if refreshed.Value == loginCookie.Value {
		t.Error("refresh returned the same refresh token")
	}
	wantStatus(t, serve(r, http.MethodPost, "/auth/refresh", "", withCookie(loginCookie)), http.StatusUnauthorized)

	// Logout deletes the cookie and ends the session.
	rec = serve(r, http.MethodPost, "/auth/logout", "", withCookie(refreshed))
	wantStatus(t, rec, http.StatusOK)
	if c := refreshCookie(t, rec); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("logout did not delete the cookie: %+v", c)
	}
	wantStatus(t, serve(r, http.MethodPost, "/auth/refresh", "", withCookie(refreshed)), http.StatusUnauthorized)
}

func TestLogoutWithoutCookie(t *testing.T) {
	rec := serve(newTestRouter(), http.MethodPost, "/auth/logout", "")
	wantStatus(t, rec, http.StatusOK)
	if c := refreshCookie(t, rec); c.MaxAge >= 0 {
		t.Errorf("logout did not delete the cookie: %+v", c)
	}
}

func TestHandlerErrors(t *testing.T) {
	r := newTestRouter()
	wantStatus(t, serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123"}`), http.StatusCreated)

	tests := []struct {
		name, method, path, body string
		wantStatus               int
		wantMessage              string
	}{
		{"register: bad email, short password", http.MethodPost, "/auth/register", `{"email":"ann","password":"short"}`, http.StatusBadRequest, "Validation failed"},
		{"register: cut-off JSON", http.MethodPost, "/auth/register", `{"email":`, http.StatusBadRequest, "Invalid JSON body"},
		{"register: empty body", http.MethodPost, "/auth/register", "", http.StatusBadRequest, "Request body is empty"},
		{"register: taken email", http.MethodPost, "/auth/register", `{"email":"Ann@Example.com","password":"password123"}`, http.StatusConflict, "Email is already registered"},
		{"login: missing password", http.MethodPost, "/auth/login", `{"email":"ann@example.com"}`, http.StatusBadRequest, "Validation failed"},
		{"login: wrong password", http.MethodPost, "/auth/login", `{"email":"ann@example.com","password":"password124"}`, http.StatusUnauthorized, "Invalid email or password"},
		{"refresh: no cookie", http.MethodPost, "/auth/refresh", "", http.StatusUnauthorized, "Refresh token is missing"},
		{"me: no token", http.MethodGet, "/auth/me", "", http.StatusUnauthorized, "Missing bearer token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(r, tt.method, tt.path, tt.body)
			wantStatus(t, rec, tt.wantStatus)
			if got := decode[response.Failure](t, rec); got.Message != tt.wantMessage {
				t.Errorf("got message %q, want %q", got.Message, tt.wantMessage)
			}
		})
	}
}
