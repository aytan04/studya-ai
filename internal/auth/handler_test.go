package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	os.Exit(m.Run())
}

// newTestRouter mounts the routes the way server.NewRouter does, on a fake
// store, Redis on miniredis, a fakeMailer and a fake Google (see newTestAPI).
func newTestRouter(t *testing.T) *gin.Engine {
	t.Helper()
	return newTestAPI(t).r
}

// newTestRouterWithRedis is newTestRouter, and the in-memory Redis behind its
// blocklist, for tests that look inside.
func newTestRouterWithRedis(t *testing.T) (*gin.Engine, *miniredis.Miniredis) {
	t.Helper()
	api := newTestAPI(t)
	return api.r, api.mr
}

// testAPI is newTestRouter's router and what is behind it, for tests that look
// inside, or set what Google answers. Background work, like sending an email,
// runs at once, before the response is written.
type testAPI struct {
	r      *gin.Engine
	mr     *miniredis.Miniredis
	mailer *fakeMailer
	google *fakeVerifier
}

func newTestAPI(t *testing.T) testAPI {
	t.Helper()
	rdb, mr := newTestRedis(t)
	blocklist := NewRedisBlocklist(rdb)
	api := testAPI{mr: mr, mailer: &fakeMailer{}, google: &fakeVerifier{}}
	svc := NewService(newFakeStore(), newTestTokens(), blocklist, PasswordReset{
		Store:       NewRedisResetStore(rdb),
		Mailer:      api.mailer,
		TTL:         30 * time.Minute,
		FrontendURL: testFrontendURL,
	}, api.google, testLogger)
	svc.runAsync = func(work func()) { work() }
	api.r = gin.New()
	api.r.Use(middleware.ErrorHandler())
	authn := NewAuthenticator(svc.tokens, blocklist, testLogger)
	RegisterRoutes(api.r, NewHandler(svc, &config.Config{}), gin.HandlersChain{authn.RequireAuth()}, RouteLimits{})
	return api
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

// wantNoSecrets fails the test if the body holds a password hash or a refresh
// token hash. The refresh token itself may be there: clients without cookies
// need it.
func wantNoSecrets(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	// In lower case, so passwordHash, PasswordHash and password_hash all count.
	body := strings.ToLower(rec.Body.String())
	for _, s := range []string{"passwordhash", "password_hash", "refreshtokenhash", "refresh_token_hash", "$argon2id$"} {
		if strings.Contains(body, s) {
			t.Errorf("the body holds %q: %s", s, rec.Body)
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
			RefreshToken     string    `json:"refreshToken"`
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
	r := newTestRouter(t)

	// Register: user and both tokens in the body, the refresh token in the cookie too.
	rec := serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`)
	wantStatus(t, rec, http.StatusCreated)
	wantNoSecrets(t, rec)
	registered := decode[sessionBody](t, rec)
	user, tokens := registered.Data.User, registered.Data.Tokens
	if !registered.Success || user.Email != "ann@example.com" || user.Name != "Ann" || !user.HasPassword || tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Fatalf("unexpected body: %s", rec.Body)
	}
	if !tokens.AccessExpiresAt.After(time.Now()) || !tokens.RefreshExpiresAt.After(tokens.AccessExpiresAt) {
		t.Errorf("unexpected expiry times: %s", rec.Body)
	}
	cookie := refreshCookie(t, rec)
	if cookie.Value != tokens.RefreshToken {
		t.Error("the body and the cookie hold different refresh tokens")
	}
	if !cookie.HttpOnly || cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/auth" {
		t.Errorf("unexpected cookie attributes: %+v", cookie)
	}
	// The cookie expires with the refresh token, an hour after its issue.
	// Max-Age counts from a moment later, so it may come out a second short.
	if !cookie.Expires.Equal(tokens.RefreshExpiresAt) || cookie.MaxAge < 3599 || cookie.MaxAge > 3600 {
		t.Errorf("cookie expires at %v (Max-Age %d), want %v (an hour)", cookie.Expires, cookie.MaxAge, tokens.RefreshExpiresAt)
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
	if !loginCookie.HttpOnly || loginCookie.SameSite != http.SameSiteLaxMode || loginCookie.Path != "/auth" {
		t.Errorf("unexpected login cookie attributes: %+v", loginCookie)
	}

	// Refresh with the cookie and no body swaps it for a new one.
	rec = serve(r, http.MethodPost, "/auth/refresh", "", withCookie(loginCookie))
	wantStatus(t, rec, http.StatusOK)
	wantNoSecrets(t, rec)
	access := decode[sessionBody](t, rec).Data.Tokens.AccessToken
	if access == "" {
		t.Errorf("refresh returned no access token: %s", rec.Body)
	}
	refreshed := refreshCookie(t, rec)
	if refreshed.Value == loginCookie.Value {
		t.Error("refresh returned the same refresh token")
	}

	// Logout, with the access token, deletes the cookie, ends the session and
	// revokes both tokens.
	rec = serve(r, http.MethodPost, "/auth/logout", "", withBearer(access), withCookie(refreshed))
	wantStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"message":"Logged out"`) {
		t.Errorf("unexpected logout body: %s", rec.Body)
	}
	if c := refreshCookie(t, rec); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("logout did not delete the cookie: %+v", c)
	}
	wantStatus(t, serve(r, http.MethodPost, "/auth/refresh", "", withCookie(refreshed)), http.StatusUnauthorized)
	wantStatus(t, serve(r, http.MethodGet, "/auth/me", "", withBearer(access)), http.StatusUnauthorized)

	// The access token is on the blocklist: it cannot even log out again.
	rec = serve(r, http.MethodPost, "/auth/logout", "", withBearer(access))
	wantStatus(t, rec, http.StatusUnauthorized)
	if got := decode[response.Failure](t, rec).Message; got != "Token has been revoked" {
		t.Errorf("got message %q, want %q", got, "Token has been revoked")
	}
}

// Logout needs the access token, but not the refresh cookie.
func TestLogoutWithoutCookie(t *testing.T) {
	r := newTestRouter(t)
	rec := serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`)
	wantStatus(t, rec, http.StatusCreated)
	access := decode[sessionBody](t, rec).Data.Tokens.AccessToken

	rec = serve(r, http.MethodPost, "/auth/logout", "", withBearer(access))
	wantStatus(t, rec, http.StatusOK)
	if c := refreshCookie(t, rec); c.MaxAge >= 0 {
		t.Errorf("logout did not delete the cookie: %+v", c)
	}
}

// A body that fails validation gets 400, and errors names every bad field the
// way the JSON body does.
func TestValidationErrors(t *testing.T) {
	r := newTestRouter(t)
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
		{"forgot-password: invalid email", "/auth/forgot-password", `{"email":"not-an-email"}`, []string{"email must be a valid email"}},
		{"forgot-password: no email", "/auth/forgot-password", `{}`, []string{"email is required"}},
		{"reset-password: nothing", "/auth/reset-password", `{}`, []string{"token is required", "newPassword is required"}},
		{"reset-password: password 123", "/auth/reset-password", `{"token":"1.abc","newPassword":"123"}`, []string{"newPassword must be at least 8"}},
		{"reset-password: password over 128", "/auth/reset-password", `{"token":"1.abc","newPassword":"` + longPassword + `"}`, []string{"newPassword must be at most 128"}},
		{"reset-password: token over 200", "/auth/reset-password", `{"token":"` + strings.Repeat("a", 201) + `","newPassword":"password123"}`, []string{"token must be at most 200"}},
		{"google: no token", "/auth/google", `{}`, []string{"accessToken is required"}},
		{"google: token over 4096", "/auth/google", `{"accessToken":"` + strings.Repeat("a", 4097) + `"}`, []string{"accessToken must be at most 4096"}},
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
	r := newTestRouter(t)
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
		{"refresh: no cookie", http.MethodPost, "/auth/refresh", "", http.StatusUnauthorized, "Refresh token missing"},
		{"refresh: no cookie, body not JSON", http.MethodPost, "/auth/refresh", `{"refreshToken":`, http.StatusBadRequest, "Invalid JSON body"},
		{"logout: no token", http.MethodPost, "/auth/logout", "", http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"me: no token", http.MethodGet, "/auth/me", "", http.StatusUnauthorized, "Missing or invalid Authorization header"},
		{"reset-password: bad token", http.MethodPost, "/auth/reset-password", `{"token":"abc","newPassword":"password123"}`, http.StatusBadRequest, "Invalid or expired reset token"},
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

// mustRegisterVia registers Ann through r and returns her access token and the
// refresh cookie.
func mustRegisterVia(t *testing.T, r http.Handler) (string, *http.Cookie) {
	t.Helper()
	rec := serve(r, http.MethodPost, "/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`)
	wantStatus(t, rec, http.StatusCreated)
	return decode[sessionBody](t, rec).Data.Tokens.AccessToken, refreshCookie(t, rec)
}

// refreshBody is the JSON body that carries a refresh token.
func refreshBody(token string) string {
	return `{"refreshToken":"` + token + `"}`
}

// A client without cookies sends the refresh token in the body, where register
// and login hand it out too. When the request has the cookie, the body is not read.
func TestRefreshTokenFromCookieOrBody(t *testing.T) {
	r := newTestRouter(t)
	_, cookie := mustRegisterVia(t, r)

	rec := serve(r, http.MethodPost, "/auth/refresh", refreshBody(cookie.Value))
	wantStatus(t, rec, http.StatusOK)
	cookie = refreshCookie(t, rec)

	rec = serve(r, http.MethodPost, "/auth/refresh", `{"refreshToken":`, withCookie(cookie))
	wantStatus(t, rec, http.StatusOK)
}

// A refused refresh token is dead, so the 401 deletes the cookie too. Using an
// old token again is reuse: that ends the session, the newer cookie's included.
func TestRefreshFailureClearsTheCookie(t *testing.T) {
	r := newTestRouter(t)
	_, old := mustRegisterVia(t, r)
	rec := serve(r, http.MethodPost, "/auth/refresh", "", withCookie(old))
	wantStatus(t, rec, http.StatusOK)
	newer := refreshCookie(t, rec)

	refused := map[string]*http.Cookie{
		"not a JWT":  {Name: refreshCookieName, Value: "not-a-jwt"},
		"used again": old,
	}
	for name, c := range refused {
		rec := serve(r, http.MethodPost, "/auth/refresh", "", withCookie(c))
		wantStatus(t, rec, http.StatusUnauthorized)
		if c := refreshCookie(t, rec); c.MaxAge >= 0 || c.Value != "" {
			t.Errorf("%s: the 401 did not delete the cookie: %+v", name, c)
		}
	}
	wantStatus(t, serve(r, http.MethodPost, "/auth/refresh", "", withCookie(newer)), http.StatusUnauthorized)
}

func TestRefreshCookieIsDead(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"invalid token", invalidRefreshToken(errors.New("token is malformed")), true},
		{"no session", invalidRefreshToken(errNoSession), true},
		{"reuse detected", invalidRefreshToken(errTokenReused), true},
		{"lost the swap to another request", invalidRefreshToken(ErrRefreshTokenChanged), false},
		{"Redis down", response.New(http.StatusServiceUnavailable, "Service temporarily unavailable"), false},
		{"database error", errors.New("connection reset by peer"), false},
	}
	for _, tt := range tests {
		if got := refreshCookieIsDead(tt.err); got != tt.want {
			t.Errorf("%s: refreshCookieIsDead = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// Logout revokes a refresh token sent in the body too. A body that is not JSON
// only means there is no refresh token: the logout still succeeds.
func TestLogoutTakesTheRefreshTokenFromTheBody(t *testing.T) {
	r, mr := newTestRouterWithRedis(t)
	access, cookie := mustRegisterVia(t, r)
	wantStatus(t, serve(r, http.MethodPost, "/auth/logout", refreshBody(cookie.Value), withBearer(access)), http.StatusOK)
	claims, err := newTestTokens().Parse(cookie.Value, TokenRefresh)
	if err != nil {
		t.Fatal(err)
	}
	if !mr.Exists("auth:blocklist:" + claims.ID) {
		t.Error("the refresh token from the body is not on the blocklist")
	}

	rec := serve(r, http.MethodPost, "/auth/login", `{"email":"ann@example.com","password":"password123"}`)
	wantStatus(t, rec, http.StatusOK)
	access = decode[sessionBody](t, rec).Data.Tokens.AccessToken
	wantStatus(t, serve(r, http.MethodPost, "/auth/logout", "{", withBearer(access)), http.StatusOK)
}

// messageBody is the JSON of a response whose data is only a message.
type messageBody struct {
	Data struct {
		Message string `json:"message"`
	} `json:"data"`
}

// Forgot-password answers an unknown email exactly as it answers Ann's, for
// which the link goes out.
func TestForgotPasswordHandler(t *testing.T) {
	api := newTestAPI(t)
	mustRegisterVia(t, api.r)

	known := serve(api.r, http.MethodPost, "/auth/forgot-password", `{"email":"Ann@Example.com"}`)
	wantStatus(t, known, http.StatusOK)
	if got := decode[messageBody](t, known).Data.Message; got != "If an account with that email exists, we sent a reset link." {
		t.Errorf("got message %q", got)
	}
	if sent := api.mailer.emails(); len(sent) != 1 || sent[0].ToEmail != "ann@example.com" {
		t.Fatalf("sent %d emails, want the link to ann@example.com", len(sent))
	}

	unknown := serve(api.r, http.MethodPost, "/auth/forgot-password", `{"email":"bob@example.com"}`)
	wantStatus(t, unknown, http.StatusOK)
	if unknown.Body.String() != known.Body.String() {
		t.Errorf("unknown email: %s, want the answer Ann's email got: %s", unknown.Body, known.Body)
	}
	if sent := api.mailer.emails(); len(sent) != 1 {
		t.Errorf("sent %d emails, want still only Ann's", len(sent))
	}
}

// The token from the link sets a new password. That ends the session, so the
// response deletes the refresh cookie, and the old cookie no longer refreshes.
func TestResetPasswordHandler(t *testing.T) {
	api := newTestAPI(t)
	_, cookie := mustRegisterVia(t, api.r)
	wantStatus(t, serve(api.r, http.MethodPost, "/auth/forgot-password", `{"email":"ann@example.com"}`), http.StatusOK)
	token := resetTokenIn(t, api.mailer.last(t))

	rec := serve(api.r, http.MethodPost, "/auth/reset-password", `{"token":"`+token+`","newPassword":"new password 456"}`, withCookie(cookie))
	wantStatus(t, rec, http.StatusOK)
	if got := decode[messageBody](t, rec).Data.Message; got != "Password updated. Please log in again." {
		t.Errorf("got message %q", got)
	}
	if c := refreshCookie(t, rec); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("the reset did not delete the cookie: %+v", c)
	}
	wantStatus(t, serve(api.r, http.MethodPost, "/auth/refresh", "", withCookie(cookie)), http.StatusUnauthorized)
	wantStatus(t, serve(api.r, http.MethodPost, "/auth/login", `{"email":"ann@example.com","password":"new password 456"}`), http.StatusOK)

	// The link works once. A refused token leaves the cookie alone.
	rec = serve(api.r, http.MethodPost, "/auth/reset-password", `{"token":"`+token+`","newPassword":"third password 789"}`)
	wantStatus(t, rec, http.StatusBadRequest)
	if got := decode[response.Failure](t, rec).Message; got != "Invalid or expired reset token" {
		t.Errorf("got message %q, want %q", got, "Invalid or expired reset token")
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("a refused reset set cookies: %v", cookies)
	}
}

// Google sign-in answers as login does: the user and tokens in the body, and
// the refresh token in the cookie too, which then refreshes like any other.
func TestLoginWithGoogleHandler(t *testing.T) {
	api := newTestAPI(t)
	api.google.user = annOnGoogle

	rec := serve(api.r, http.MethodPost, "/auth/google", `{"accessToken":"ya29.a-google-access-token"}`)
	wantStatus(t, rec, http.StatusOK)
	wantNoSecrets(t, rec)
	body := decode[sessionBody](t, rec)
	if user := body.Data.User; !body.Success || user.Email != "ann@gmail.com" || user.Name != "Ann Lee" || user.HasPassword || body.Data.Tokens.AccessToken == "" {
		t.Fatalf("unexpected body: %s", rec.Body)
	}
	cookie := refreshCookie(t, rec)
	if cookie.Value != body.Data.Tokens.RefreshToken || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/auth" {
		t.Errorf("unexpected cookie: %+v", cookie)
	}
	wantStatus(t, serve(api.r, http.MethodPost, "/auth/refresh", "", withCookie(cookie)), http.StatusOK)
}

// A Google sign-in that fails gets the service's status and message, and no cookie.
func TestLoginWithGoogleHandlerErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		verifier fakeVerifier
		status   int
		message  string
	}{
		"invalid token": {fakeVerifier{err: ErrInvalidGoogleToken}, http.StatusUnauthorized, "Invalid Google token"},
		"google down":   {fakeVerifier{err: ErrGoogleUnavailable}, http.StatusBadGateway, "Google sign-in is unavailable, try again later"},
	} {
		t.Run(name, func(t *testing.T) {
			api := newTestAPI(t)
			*api.google = tt.verifier

			rec := serve(api.r, http.MethodPost, "/auth/google", `{"accessToken":"ya29.a-google-access-token"}`)
			wantStatus(t, rec, tt.status)
			if got := decode[response.Failure](t, rec).Message; got != tt.message {
				t.Errorf("got message %q, want %q", got, tt.message)
			}
			if cookies := rec.Result().Cookies(); len(cookies) != 0 {
				t.Errorf("a failed sign-in set cookies: %v", cookies)
			}
		})
	}
}
