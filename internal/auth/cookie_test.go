package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/config"
)

// onlyCookie returns the one cookie rec sets.
func onlyCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1: %q", len(cookies), rec.Header().Values("Set-Cookie"))
	}
	return cookies[0]
}

func TestSetRefreshCookie(t *testing.T) {
	// An hour from now: a little less by the time the cookie is set, which
	// Max-Age rounds up to the hour.
	expiresAt := time.Now().Add(time.Hour)
	configs := map[string]*config.Config{
		"development": {AppEnv: "development"},
		"production":  {AppEnv: "production", CookieDomain: "example.com"},
	}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			setRefreshCookie(rec, cfg, "/api/v1/auth", "the-token", expiresAt)
			c := onlyCookie(t, rec)

			if c.Name != "refresh_token" || c.Value != "the-token" || c.Path != "/api/v1/auth" || c.Domain != cfg.CookieDomain {
				t.Errorf("got %+v", c)
			}
			if !c.HttpOnly || c.Secure != cfg.IsProduction() || c.SameSite != http.SameSiteLaxMode {
				t.Errorf("got HttpOnly %v, Secure %v, SameSite %v; want true, %v, Lax", c.HttpOnly, c.Secure, c.SameSite, cfg.IsProduction())
			}
			// Expires goes out in whole seconds.
			if want := expiresAt.Truncate(time.Second); !c.Expires.Equal(want) || c.MaxAge != 3600 {
				t.Errorf("got Expires %v, Max-Age %d; want %v, 3600", c.Expires, c.MaxAge, want)
			}
		})
	}
}

// A browser drops the cookie only if name, path and domain match the one it holds.
func TestClearRefreshCookie(t *testing.T) {
	rec := httptest.NewRecorder()
	clearRefreshCookie(rec, &config.Config{AppEnv: "production", CookieDomain: "example.com"}, "/api/v1/auth")
	c := onlyCookie(t, rec)

	if c.Name != "refresh_token" || c.Value != "" || c.Path != "/api/v1/auth" || c.Domain != "example.com" {
		t.Errorf("got %+v", c)
	}
	if header := rec.Header().Get("Set-Cookie"); !strings.Contains(header, "Max-Age=0") {
		t.Errorf("Set-Cookie: %s; want Max-Age=0", header)
	}
}

// The cookie's path is wherever the auth routes are mounted. Behind
// server.NewRouter that is /api/v1/auth, which a cookie for /auth never reaches.
func TestRefreshCookiePathFollowsTheRoutes(t *testing.T) {
	svc, _ := newTestService(t)
	r := gin.New()
	authn := NewAuthenticator(svc.tokens, svc.blocklist, testLogger)
	RegisterRoutes(r.Group("/api/v1"), NewHandler(svc, &config.Config{}), gin.HandlersChain{authn.RequireAuth()}, RouteLimits{})

	rec := serve(r, http.MethodPost, "/api/v1/auth/register", `{"email":"ann@example.com","password":"password123","name":"Ann"}`)
	wantStatus(t, rec, http.StatusCreated)
	if path := refreshCookie(t, rec).Path; path != "/api/v1/auth" {
		t.Errorf("got cookie path %q, want /api/v1/auth", path)
	}
}
