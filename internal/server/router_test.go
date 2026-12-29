package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/ratelimit"
	"github.com/aytan04/studya/internal/response"
)

// testOrigin is the frontend the test config lets in.
const testOrigin = "http://localhost:5173"

// testConfig leaves rate limiting off (RateLimitEnabled is false).
func testConfig() *config.Config {
	return &config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
		AllowedOrigins:   []string{testOrigin},
		SwaggerEnabled:   true, // as in development
	}
}

// newTestRouter builds the real router. The requests below are rejected before
// anything reaches the database or the blocklist, so Queries needs no
// connection behind it and Blocklist can be nil.
func newTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	return NewRouter(Deps{
		Config:  cfg,
		Logger:  slog.New(slog.DiscardHandler),
		Queries: db.New(nil),
		Tokens:  auth.NewTokenManager(cfg),
	})
}

// Without a database the router still builds and serves, minus the auth routes.
func TestRouterWithoutDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRouter(Deps{Config: testConfig(), Logger: slog.New(slog.DiscardHandler)})

	tests := []struct {
		method, path string
		wantStatus   int
	}{
		{http.MethodGet, "/health", http.StatusOK},
		{http.MethodPost, "/api/v1/auth/login", http.StatusNotFound},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(`{}`)))
		if rec.Code != tt.wantStatus {
			t.Errorf("%s %s: got status %d, want %d: %s", tt.method, tt.path, rec.Code, tt.wantStatus, rec.Body)
		}
	}
}

// NewRouter believes X-Forwarded-For only from Config.TrustedProxies, so a
// client cannot pick its own IP. httptest.NewRequest comes from 192.0.2.1.
func TestClientIPTrustsOnlyTrustedProxies(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name    string
		proxies []string
		want    string
	}{
		{"no trusted proxies", nil, "192.0.2.1"},
		{"from a trusted proxy", []string{"192.0.2.0/24"}, "203.0.113.7"},
		{"from an untrusted address", []string{"10.0.0.0/8"}, "192.0.2.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.TrustedProxies = tt.proxies
			r := NewRouter(Deps{Config: cfg, Logger: slog.New(slog.DiscardHandler)})
			r.GET("/ip", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })

			req := httptest.NewRequest(http.MethodGet, "/ip", nil)
			req.Header.Set("X-Forwarded-For", "203.0.113.7")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if got := rec.Body.String(); got != tt.want {
				t.Errorf("ClientIP() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidationErrorsUseJSONFieldNames(t *testing.T) {
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"email":"ann","password":"short"}`)
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", body))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400: %s", rec.Code, rec.Body)
	}
	var failure response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, f := range failure.Errors {
		fields = append(fields, f.Field)
	}
	if strings.Join(fields, ",") != "email,password,name" {
		t.Errorf("got fields %v, want [email password name]", fields)
	}
}

// Every route needs a signed-in user but the public ones listed here, which
// rate limits guard by IP instead: a route added later without RequireAuth
// fails this test. The requests carry no token, so RequireAuth refuses them
// before anything reaches the database.
func TestEveryRouteButThePublicOnesNeedsAToken(t *testing.T) {
	public := map[string]bool{
		"GET /health":                       true,
		"POST /api/v1/auth/register":        true,
		"POST /api/v1/auth/login":           true,
		"POST /api/v1/auth/google":          true,
		"POST /api/v1/auth/refresh":         true,
		"POST /api/v1/auth/forgot-password": true,
		"POST /api/v1/auth/reset-password":  true,
		// The contact form: anyone may write. Its limit is by IP.
		"POST /api/v1/contact": true,
		// Swagger UI and its docs (only with SWAGGER_ENABLED): pages, no data.
		"GET /swagger/*any": true,
	}
	// The WebSocket needs a signed-in user too, but not RequireAuth: it
	// checks the ticket or the Authorization header itself, after the
	// upgrade, and refuses with the close code 4401, never a 401. A request
	// that is not an upgrade gets 426 before any of that: internal/ws and
	// socket_test.go test the rest.
	socket := map[string]bool{"GET /chat": true}
	r := newTestRouter()
	param := regexp.MustCompile(`:[^/]+`) // a path parameter such as :id
	seen := map[string]bool{}
	for _, route := range r.Routes() {
		name := route.Method + " " + route.Path
		seen[name] = true
		if public[name] {
			continue
		}
		if socket[name] {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(route.Method, route.Path, nil))
			if rec.Code != http.StatusUpgradeRequired {
				t.Errorf("%s without an upgrade: got status %d, want 426", name, rec.Code)
			}
			continue
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(route.Method, param.ReplaceAllString(route.Path, "1"), strings.NewReader(`{}`)))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a token: got status %d, want 401", name, rec.Code)
		}
	}
	for name := range public {
		if !seen[name] {
			t.Errorf("%s is listed as public, but there is no such route", name)
		}
	}
	for name := range socket {
		if !seen[name] {
			t.Errorf("%s is listed as the WebSocket, but there is no such route", name)
		}
	}
}

func TestMeRequiresAccessToken(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("got status %d, want 401: %s", rec.Code, rec.Body)
	}
}

// The router hands Deps.Blocklist to RequireAuth: a revoked access token is
// refused before any handler runs, so Queries needs no connection behind it.
func TestRouterChecksTheBlocklist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	tokens := auth.NewTokenManager(cfg)
	pair, err := tokens.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := tokens.Parse(pair.AccessToken, auth.TokenAccess)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	blocklist := auth.NewRedisBlocklist(rdb)
	if err := blocklist.Revoke(context.Background(), claims.ID, claims.ExpiresAt.Time); err != nil {
		t.Fatal(err)
	}
	r := NewRouter(Deps{
		Config:    cfg,
		Logger:    slog.New(slog.DiscardHandler),
		Queries:   db.New(nil),
		Tokens:    tokens,
		Blocklist: blocklist,
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Token has been revoked") {
		t.Errorf("got status %d, want 401 Token has been revoked: %s", rec.Code, rec.Body)
	}
}

// fakeLimiter records every key it is asked to count, and refuses the keys
// that start with deny.
type fakeLimiter struct {
	deny string // "" refuses none
	keys []string
}

func (f *fakeLimiter) Allow(_ context.Context, key string, limit redis_rate.Limit) (*redis_rate.Result, error) {
	f.keys = append(f.keys, key)
	if f.deny != "" && strings.HasPrefix(key, f.deny) {
		return &redis_rate.Result{Limit: limit, Allowed: 0, Remaining: 0, RetryAfter: 30 * time.Second}, nil
	}
	return &redis_rate.Result{Limit: limit, Allowed: 1, Remaining: limit.Burst - 1, RetryAfter: -1}, nil
}

// limitedRouter is the real router with rate limiting on, counted by l, and an
// access token for user 42. Requests come from 192.0.2.1 (httptest.NewRequest).
func limitedRouter(t *testing.T, l ratelimit.Limiter) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	cfg.RateLimitEnabled = true
	tokens := auth.NewTokenManager(cfg)
	pair, err := tokens.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRouter(Deps{
		Config:    cfg,
		Logger:    slog.New(slog.DiscardHandler),
		Queries:   db.New(nil),
		Tokens:    tokens,
		Blocklist: auth.NewRedisBlocklist(rdb),
		Limiter:   l,
	}), pair.AccessToken
}

// Every request counts against the global limit first, then its route's own.
// The fake refuses the route's limit, so no handler runs (and neither Queries
// nor DB needs a connection): the 429 shows which limit the route has, and
// carries CORS headers. A signed-in route counts by the user, which
// RequireAuth finds first, against the user limit; one with a limit of its own
// counts against that one next.
func TestRoutesAreRateLimited(t *testing.T) {
	const ip = "192.0.2.1"
	tests := []struct {
		method, path string
		signedIn     bool
		rule         ratelimit.Rule
		key          string
	}{
		{http.MethodPost, "/api/v1/auth/register", false, ratelimit.Register, ip},
		{http.MethodPost, "/api/v1/auth/login", false, ratelimit.Login, ip},
		{http.MethodPost, "/api/v1/auth/google", false, ratelimit.Google, ip},
		{http.MethodPost, "/api/v1/auth/refresh", false, ratelimit.Refresh, ip},
		{http.MethodPost, "/api/v1/auth/forgot-password", false, ratelimit.ForgotPassword, ip},
		{http.MethodPost, "/api/v1/auth/reset-password", false, ratelimit.ResetPassword, ip},
		{http.MethodPost, "/api/v1/auth/logout", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/auth/me", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/settings/profile", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/settings/profile", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/workspaces", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/workspaces", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/workspaces/1/overview", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/workspaces/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/workspaces/1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/workspaces/1/members", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/workspaces/1/members/2", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/workspaces/1/members/2", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/workspaces/1/members/me", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/workspaces/1/invites", true, ratelimit.Invite, "42"},
		{http.MethodPost, "/api/v1/invites/accept", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/workbenches", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/workbenches?workspaceId=1", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/workbenches/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/workbenches/1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/workbenches/1/resources", true, ratelimit.User, "42"},
		{http.MethodPut, "/api/v1/workbenches/1/resources", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/resources/upload?workspaceId=1", true, ratelimit.Upload, "42"},
		{http.MethodGet, "/api/v1/resources?workspaceId=1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/resources/1/content", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/resources/1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/resource-groups", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/resource-groups?workspaceId=1", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/resource-groups/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/resource-groups/1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/resource-groups/1/resources/2", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/resource-groups/1/resources/2", true, ratelimit.User, "42"},
		// POST /questions counts ai-generate too, but in its service, after
		// its checks: see questions_test.go.
		{http.MethodPost, "/api/v1/questions", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/questions?workbenchId=1", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/questions/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/questions/1", true, ratelimit.User, "42"},
		// Regenerate and the PDF export count ai-regenerate and export too,
		// in their service, after their checks: see regenerate_export_test.go.
		{http.MethodPost, "/api/v1/questions/1/regenerate", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/questions/export/pdf?workbenchId=1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/quizzes", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/quizzes?workspaceId=1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/quizzes/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/quizzes/1", true, ratelimit.User, "42"},
		// An attempt counts quiz-attempt too, but in its service, once it has
		// found the quiz: see attempts_test.go.
		{http.MethodPost, "/api/v1/quizzes/1/attempts", true, ratelimit.User, "42"},
		// POST /flashcards/sets counts ai-generate too, in its service, after
		// its checks, as POST /questions does: see flashcards_test.go.
		{http.MethodPost, "/api/v1/flashcards/sets", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/flashcards/sets?workspaceId=1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/flashcards/sets/1", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/flashcards/sets/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/flashcards/sets/1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/flashcards/sets/1/cards", true, ratelimit.User, "42"},
		{http.MethodPatch, "/api/v1/flashcards/cards/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/flashcards/cards/1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/chat", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/chat?workbenchId=1", true, ratelimit.User, "42"},
		{http.MethodGet, "/api/v1/chat/1", true, ratelimit.User, "42"},
		{http.MethodDelete, "/api/v1/chat/1", true, ratelimit.User, "42"},
		{http.MethodPost, "/api/v1/chat/ws-ticket", true, ratelimit.WSTicket, "42"},
		// The WebSocket's handshake, by IP: its sign-in comes after.
		{http.MethodGet, "/chat", false, ratelimit.WSConnect, ip},
		// The public contact form, by IP.
		{http.MethodPost, "/api/v1/contact", false, ratelimit.Contact, ip},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			l := &fakeLimiter{deny: "rl:" + tt.rule.Name + ":"}
			r, token := limitedRouter(t, l)
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(`{}`))
			req.Header.Set("Origin", testOrigin)
			if tt.signedIn {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			want := []string{"rl:global:" + ip}
			if tt.signedIn && tt.rule.Name != ratelimit.User.Name {
				want = append(want, "rl:"+ratelimit.User.Name+":"+tt.key)
			}
			want = append(want, "rl:"+tt.rule.Name+":"+tt.key)
			if !slices.Equal(l.keys, want) {
				t.Errorf("counted %q, want %q", l.keys, want)
			}
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("got status %d, want 429: %s", rec.Code, rec.Body)
			}
			for header, want := range map[string]string{
				"X-RateLimit-Limit":           strconv.Itoa(tt.rule.Limit.Rate),
				"Retry-After":                 "30",
				"Access-Control-Allow-Origin": testOrigin,
			} {
				if got := rec.Header().Get(header); got != want {
					t.Errorf("%s: %q, want %q", header, got, want)
				}
			}
		})
	}
}

// GET /questions/export/pdf and the routes with a question id never take
// each other's requests: each request below reaches the handler it is for,
// which refuses it before anything needs the database. A GET /questions/:id
// added later still leaves /export/pdf to its own handler.
func TestQuestionRoutesDoNotClash(t *testing.T) {
	r, token := limitedRouter(t, &fakeLimiter{})
	send := func(method, path string) (int, string) {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var f response.Failure
		_ = json.Unmarshal(rec.Body.Bytes(), &f)
		if f.Message == "" {
			return rec.Code, rec.Body.String()
		}
		return rec.Code, f.Message
	}
	tests := []struct {
		method, path string
		status       int
		message      string
	}{
		{http.MethodGet, "/api/v1/questions/export/pdf", http.StatusBadRequest, "Validation failed"}, // the export, without workbenchId
		{http.MethodPatch, "/api/v1/questions/export", http.StatusBadRequest, "Invalid id"},
		{http.MethodDelete, "/api/v1/questions/export", http.StatusBadRequest, "Invalid id"},
		{http.MethodPost, "/api/v1/questions/export/regenerate", http.StatusBadRequest, "Invalid id"},
		{http.MethodPost, "/api/v1/questions/export/pdf", http.StatusNotFound, "Route not found"},
		{http.MethodGet, "/api/v1/questions/1/regenerate", http.StatusNotFound, "Route not found"},
	}
	for _, tt := range tests {
		if status, message := send(tt.method, tt.path); status != tt.status || message != tt.message {
			t.Errorf("%s %s: %d %q, want %d %q", tt.method, tt.path, status, message, tt.status, tt.message)
		}
	}

	r.GET("/api/v1/questions/:id", func(c *gin.Context) { c.String(http.StatusOK, "question "+c.Param("id")) })
	if status, message := send(http.MethodGet, "/api/v1/questions/export/pdf"); status != http.StatusBadRequest || message != "Validation failed" {
		t.Errorf("with GET /questions/:id: the export got %d %q, want its own 400", status, message)
	}
	if status, body := send(http.MethodGet, "/api/v1/questions/7"); status != http.StatusOK || body != "question 7" {
		t.Errorf("GET /questions/7: %d %q, want the new route", status, body)
	}
}

// Uptime checkers call GET /health often: no limit counts it. (Nor a
// preflight: see cors_test.go.)
func TestHealthIsNotRateLimited(t *testing.T) {
	l := &fakeLimiter{}
	r, _ := limitedRouter(t, l)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rec.Code != http.StatusOK || len(l.keys) > 0 {
		t.Errorf("got status %d, counted %q; want 200, nothing counted", rec.Code, l.keys)
	}
}

// redisRouter is the real router with the real limiter, redis_rate on
// miniredis, trusting the given proxies.
func redisRouter(t *testing.T, trustedProxies []string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	cfg.RateLimitEnabled = true
	cfg.TrustedProxies = trustedProxies
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRouter(Deps{
		Config:    cfg,
		Logger:    slog.New(slog.DiscardHandler),
		Queries:   db.New(nil),
		Tokens:    auth.NewTokenManager(cfg),
		Blocklist: auth.NewRedisBlocklist(rdb),
		Limiter:   redis_rate.NewLimiter(rdb),
	})
}

// Six logins from one client, in the real middleware order with the real
// limiter: the first five reach the handler (which refuses the empty body), the
// sixth gets 429. Another client still gets through, unless all it changed is
// an X-Forwarded-For that no trusted proxy vouches for.
func TestLoginIsLimitedPerIP(t *testing.T) {
	// from makes a request arrive from remoteAddr, with forwardedFor in
	// X-Forwarded-For if it is not "".
	from := func(remoteAddr, forwardedFor string) func(*http.Request) {
		return func(req *http.Request) {
			req.RemoteAddr = remoteAddr
			if forwardedFor != "" {
				req.Header.Set("X-Forwarded-For", forwardedFor)
			}
		}
	}
	const proxy = "192.0.2.1:1234"
	tests := []struct {
		name           string
		trustedProxies []string
		client, other  func(*http.Request)
		wantOther      int
	}{
		{"another IP", nil,
			from("203.0.113.5:1234", ""), from("203.0.113.6:1234", ""), http.StatusBadRequest},
		{"another IP through a trusted proxy", []string{"192.0.2.0/24"},
			from(proxy, "203.0.113.5"), from(proxy, "203.0.113.6"), http.StatusBadRequest},
		{"X-Forwarded-For without a trusted proxy", nil,
			from(proxy, "203.0.113.5"), from(proxy, "203.0.113.6"), http.StatusTooManyRequests},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := redisRouter(t, tt.trustedProxies)
			login := func(arrive func(*http.Request)) int {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
				arrive(req)
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				return rec.Code
			}

			for i := 1; i <= 6; i++ {
				want := http.StatusBadRequest
				if i == 6 {
					want = http.StatusTooManyRequests
				}
				if got := login(tt.client); got != want {
					t.Fatalf("request %d: got status %d, want %d", i, got, want)
				}
			}
			if got := login(tt.other); got != tt.wantOther {
				t.Errorf("the other client: got status %d, want %d", got, tt.wantOther)
			}
		})
	}
}

// RATE_LIMIT_ENABLED=false: nothing is counted, so nothing is refused.
func TestRateLimitingCanBeTurnedOff(t *testing.T) {
	gin.SetMode(gin.TestMode)
	l := &fakeLimiter{deny: "rl:"}
	cfg := testConfig()
	cfg.RateLimitEnabled = false
	r := NewRouter(Deps{
		Config:  cfg,
		Logger:  slog.New(slog.DiscardHandler),
		Queries: db.New(nil),
		Tokens:  auth.NewTokenManager(cfg),
		Limiter: l,
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`)))
	// The handler ran and refused the empty body.
	if rec.Code != http.StatusBadRequest || len(l.keys) > 0 {
		t.Errorf("got status %d, counted %q; want 400, nothing counted", rec.Code, l.keys)
	}
}

// The global chain puts the security headers on every answer, a 404 too (and
// no HSTS outside production), and refuses a body over 1 MB on any JSON route.
func TestSecurityHeadersAndBodyLimit(t *testing.T) {
	r := newTestRouter()

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nowhere", nil))
	if rec.Code != http.StatusNotFound || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("got status %d, X-Content-Type-Options %q; want 404 with nosniff", rec.Code, rec.Header().Get("X-Content-Type-Options"))
	}
	if hsts := rec.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("got Strict-Transport-Security %q outside production", hsts)
	}

	body := `{"email":"` + strings.Repeat("a", int(middleware.DefaultBodyLimit)) + `"}`
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body)))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "Request body is too large") {
		t.Errorf("got status %d, want 413 Request body is too large: %.200s", rec.Code, rec.Body)
	}
}
