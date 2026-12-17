package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	os.Exit(m.Run())
}

// newTestRouter mounts the routes the way server.NewRouter does, on a fake store.
func newTestRouter() *gin.Engine {
	svc, _ := newTestService()
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	RegisterRoutes(r, NewHandler(svc, CookieConfig{MaxAge: time.Hour}))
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

// wantNoSecrets fails the test if the body holds a password or token hash, or
// the refresh token, which travels only in the cookie.
func wantNoSecrets(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := rec.Body.String()
	// In lower case, so passwordHash, PasswordHash and password_hash all count.
	for _, s := range []string{"passwordhash", "password_hash", "refreshtoken", "refresh_token", "$argon2id$"} {
		if strings.Contains(strings.ToLower(body), s) {
			t.Errorf("the body holds %q: %s", s, body)
		}
	}
	for _, c := range rec.Result().Cookies() {
		if c.Value != "" && strings.Contains(body, c.Value) {
			t.Errorf("the body holds the value of the %s cookie: %s", c.Name, body)
		}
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
	Success bool `json:"success"`
	Data    struct {
		User struct {
			Email       string `json:"email"`
			Name        string `json:"name"`
			HasPassword bool   `json:"hasPassword"`
		} `json:"user"`
		Tokens struct {
			AccessToken      string    `json:"accessToken"`
			AccessExpiresAt  time.Time `json:"accessExpiresAt"`
			RefreshExpiresAt time.Time `json:"refreshExpiresAt"`
		} `json:"tokens"`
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
	wantNoSecrets(t, rec)
	registered := decode[sessionBody](t, rec)
	user, tokens := registered.Data.User, registered.Data.Tokens
	if !registered.Success || user.Email != "ann@example.com" || user.Name != "Ann" || !user.HasPassword || tokens.AccessToken == "" {
		t.Fatalf("unexpected body: %s", rec.Body)
	}
	if !tokens.AccessExpiresAt.After(time.Now()) || !tokens.RefreshExpiresAt.After(tokens.AccessExpiresAt) {
		t.Errorf("unexpected expiry times: %s", rec.Body)
	}
	cookie := refreshCookie(t, rec)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/auth" || cookie.MaxAge != 3600 {
		t.Errorf("unexpected cookie attributes: %+v", cookie)
	}

	// The access token opens /me.
	rec = serve(r, http.MethodGet, "/auth/me", "", withBearer(tokens.AccessToken))
	wantStatus(t, rec, http.StatusOK)
	wantNoSecrets(t, rec)
	if !strings.Contains(rec.Body.String(), `"email":"ann@example.com"`) {
		t.Errorf("unexpected /me body: %s", rec.Body)
	}

	// Login, with the email in another case, sets a new cookie.
	rec = serve(r, http.MethodPost, "/auth/login", `{"email":"ANN@example.com","password":"password123"}`)
	wantStatus(t, rec, http.StatusOK)
	wantNoSecrets(t, rec)
	loginCookie := refreshCookie(t, rec)

	// Refresh swaps the cookie for a new one, and the old one stops working.
	rec = serve(r, http.MethodPost, "/auth/refresh", "", withCookie(loginCookie))
	wantStatus(t, rec, http.StatusOK)
	wantNoSecrets(t, rec)
	if decode[sessionBody](t, rec).Data.Tokens.AccessToken == "" {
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

// A body that fails validation gets 400, and errors names every bad field the
// way the JSON body does.
func TestValidationErrors(t *testing.T) {
	r := newTestRouter()
	longPassword := strings.Repeat("a", 129)

	tests := []struct {
		name, path, body string
		wantErrors       []string // field and message
	}{
		{"register: invalid email", "/auth/register", `{"email":"not-an-email","password":"password123","name":"Ann"}`, []string{"email must be a valid email"}},
		{"register: password 123", "/auth/register", `{"email":"ann@example.com","password":"123","name":"Ann"}`, []string{"password must be at least 8"}},
		{"register: password over 128", "/auth/register", `{"email":"ann@example.com","password":"` + longPassword + `","name":"Ann"}`, []string{"password must be at most 128"}},
		{"register: no name", "/auth/register", `{"email":"ann@example.com","password":"password123"}`, []string{"name is required"}},
		{"register: all wrong", "/auth/register", `{"email":"ann","password":"short"}`, []string{"email must be a valid email", "password must be at least 8", "name is required"}},
		{"login: invalid email", "/auth/login", `{"email":"not-an-email","password":"password123"}`, []string{"email must be a valid email"}},
		{"login: no password", "/auth/login", `{"email":"ann@example.com"}`, []string{"password is required"}},
		{"login: password over 128", "/auth/login", `{"email":"ann@example.com","password":"` + longPassword + `"}`, []string{"password must be at most 128"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(r, http.MethodPost, tt.path, tt.body)
			wantStatus(t, rec, http.StatusBadRequest)
			got := decode[response.Failure](t, rec)
			var errs []string
			for _, e := range got.Errors {
				errs = append(errs, e.Field+" "+e.Message)
			}
			if got.Message != "Validation failed" || !slices.Equal(errs, tt.wantErrors) {
				t.Errorf("got %q with errors %q, want %q with %q", got.Message, errs, "Validation failed", tt.wantErrors)
			}
		})
	}
}

func TestHandlerErrors(t *testing.T) {
	r := newTestRouter()
	wantStatus(t, serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`), http.StatusCreated)

	tests := []struct {
		name, method, path, body string
		wantStatus               int
		wantMessage              string
	}{
		{"register: cut-off JSON", http.MethodPost, "/auth/register", `{"email":`, http.StatusBadRequest, "Invalid JSON body"},
		{"register: empty body", http.MethodPost, "/auth/register", "", http.StatusBadRequest, "Request body is empty"},
		{"register: taken email", http.MethodPost, "/auth/register", `{"email":"Ann@Example.com","password":"password123","name":"Ann"}`, http.StatusConflict, "Email is already registered"},
		{"login: wrong password", http.MethodPost, "/auth/login", `{"email":"ann@example.com","password":"password124"}`, http.StatusUnauthorized, "Invalid email or password"},
		{"login: unknown email", http.MethodPost, "/auth/login", `{"email":"bob@example.com","password":"password123"}`, http.StatusUnauthorized, "Invalid email or password"},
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
