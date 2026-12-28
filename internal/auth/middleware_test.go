package auth

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

// revokedBlocklist returns a blocklist that holds the token with these claims.
func revokedBlocklist(t *testing.T, claims *Claims) Blocklist {
	t.Helper()
	b, _ := newTestBlocklist(t)
	if err := b.Revoke(context.Background(), claims.ID, claims.ExpiresAt.Time); err != nil {
		t.Fatal(err)
	}
	return b
}

// downBlocklist returns a blocklist whose Redis is closed.
func downBlocklist(t *testing.T) Blocklist {
	t.Helper()
	b, mr := newTestBlocklist(t)
	mr.Close()
	return b
}

// mustIssue returns a new token pair for user 42 and the claims of its access token.
func mustIssue(t *testing.T, tokens *TokenManager) (TokenPair, *Claims) {
	t.Helper()
	pair, err := tokens.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := tokens.Parse(pair.AccessToken, TokenAccess)
	if err != nil {
		t.Fatal(err)
	}
	return pair, claims
}

func TestAuthenticate(t *testing.T) {
	tokens := newTestTokens()
	pair, claims := mustIssue(t, tokens)
	b, _ := newTestBlocklist(t)

	p, err := NewAuthenticator(tokens, b, testLogger).Authenticate(context.Background(), pair.AccessToken)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if p.UserID != 42 || p.JTI != claims.ID || !p.ExpiresAt.Equal(pair.AccessExpiresAt) {
		t.Errorf("got %+v, want user 42, jti %q, expiry %v", p, claims.ID, pair.AccessExpiresAt)
	}
}

// Every refusal is an AppError ready to send. While Redis is down a token
// cannot be checked, so it gets 503 rather than the benefit of the doubt.
func TestAuthenticateRefuses(t *testing.T) {
	tokens := newTestTokens()
	pair, claims := mustIssue(t, tokens)
	// Issued an hour ago, so the 15-minute access token has expired.
	past := newTestTokens()
	past.now = func() time.Time { return time.Now().Add(-time.Hour) }
	expired, _ := mustIssue(t, past)
	empty, _ := newTestBlocklist(t)

	tests := []struct {
		name        string
		token       string
		blocklist   Blocklist
		wantStatus  int
		wantMessage string
		wantLog     string // what the log must hold; "" for an empty log
	}{
		{"not a JWT", "not-a-jwt", empty, http.StatusUnauthorized, "Invalid or expired token", ""},
		{"expired", expired.AccessToken, empty, http.StatusUnauthorized, "Invalid or expired token", ""},
		{"refresh token", pair.RefreshToken, empty, http.StatusUnauthorized, "Invalid or expired token", ""},
		{"revoked", pair.AccessToken, revokedBlocklist(t, claims), http.StatusUnauthorized, "Token has been revoked", ""},
		{"Redis down", pair.AccessToken, downBlocklist(t), http.StatusServiceUnavailable, "Service temporarily unavailable", "token blocklist unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			authn := NewAuthenticator(tokens, tt.blocklist, slog.New(slog.NewTextHandler(&logs, nil)))
			_, err := authn.Authenticate(context.Background(), tt.token)
			if got := wantAppError(t, err, tt.wantStatus).Message; got != tt.wantMessage {
				t.Errorf("got message %q, want %q", got, tt.wantMessage)
			}
			// Only the Redis error is logged: refusing a bad token is routine.
			switch logged := logs.String(); {
			case tt.wantLog == "" && logged != "":
				t.Errorf("logged %q, want nothing", logged)
			case !strings.Contains(logged, tt.wantLog):
				t.Errorf("logged %q, want it to hold %q", logged, tt.wantLog)
			}
		})
	}
}

// privateRouter serves GET /private behind authn.RequireAuth. The handler
// answers with the id of the user it sees.
func privateRouter(authn *Authenticator) *gin.Engine {
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/private", authn.RequireAuth(), func(c *gin.Context) {
		c.String(http.StatusOK, strconv.FormatInt(MustCurrentUser(c).UserID, 10))
	})
	return r
}

func TestRequireAuth(t *testing.T) {
	tokens := newTestTokens()
	pair, _ := mustIssue(t, tokens)
	revokedPair, revokedClaims := mustIssue(t, tokens)
	r := privateRouter(NewAuthenticator(tokens, revokedBlocklist(t, revokedClaims), testLogger))

	const badHeader = "Missing or invalid Authorization header"
	tests := []struct {
		name        string
		header      string
		wantStatus  int
		wantMessage string
	}{
		{"valid token", "Bearer " + pair.AccessToken, http.StatusOK, ""},
		{"scheme in lower case", "bearer " + pair.AccessToken, http.StatusOK, ""},
		{"no header", "", http.StatusUnauthorized, badHeader},
		{"other scheme", "Basic " + pair.AccessToken, http.StatusUnauthorized, badHeader},
		{"scheme only", "Bearer", http.StatusUnauthorized, badHeader},
		{"scheme and a space, no token", "Bearer ", http.StatusUnauthorized, badHeader},
		{"two spaces", "Bearer  " + pair.AccessToken, http.StatusUnauthorized, badHeader},
		{"not a JWT", "Bearer not-a-jwt", http.StatusUnauthorized, "Invalid or expired token"},
		{"refresh token", "Bearer " + pair.RefreshToken, http.StatusUnauthorized, "Invalid or expired token"},
		{"revoked token", "Bearer " + revokedPair.AccessToken, http.StatusUnauthorized, "Token has been revoked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(r, http.MethodGet, "/private", "", func(req *http.Request) {
				if tt.header != "" {
					req.Header.Set("Authorization", tt.header)
				}
			})
			wantStatus(t, rec, tt.wantStatus)
			if tt.wantStatus == http.StatusOK {
				if rec.Body.String() != "42" {
					t.Errorf("handler saw user %q, want 42", rec.Body)
				}
				return
			}
			if got := decode[response.Failure](t, rec).Message; got != tt.wantMessage {
				t.Errorf("got message %q, want %q", got, tt.wantMessage)
			}
		})
	}

	// While Redis is down, not even a valid token gets in.
	down := privateRouter(NewAuthenticator(tokens, downBlocklist(t), testLogger))
	wantStatus(t, serve(down, http.MethodGet, "/private", "", withBearer(pair.AccessToken)), http.StatusServiceUnavailable)
}

// On a route without RequireAuth there is no caller: CurrentUser says so, and
// MustCurrentUser panics, which Recovery turns into 500.
// BearerToken takes "Bearer <token>" with the scheme in any case, and
// nothing else: no other scheme, no empty token, no space in the token.
// RequireAuth and the WebSocket's handshake both rely on it.
func TestBearerToken(t *testing.T) {
	for header, want := range map[string]string{
		"Bearer abc":  "abc",
		"bearer abc":  "abc",
		"BEARER abc":  "abc",
		"Bearer":      "",
		"Bearer ":     "",
		"Bearer  abc": "",
		"Bearer a b":  "",
		"Basic abc":   "",
		"":            "",
	} {
		got, ok := BearerToken(header)
		if got != want || ok != (want != "") {
			t.Errorf("BearerToken(%q) = %q, %v; want %q, %v", header, got, ok, want, want != "")
		}
	}
}

func TestCurrentUserWithoutRequireAuth(t *testing.T) {
	r := gin.New()
	r.Use(middleware.ErrorHandler(), middleware.Recovery(testLogger))
	r.GET("/current", func(c *gin.Context) {
		_, ok := CurrentUser(c)
		c.String(http.StatusOK, strconv.FormatBool(ok))
	})
	r.GET("/must", func(c *gin.Context) {
		MustCurrentUser(c)
		c.Status(http.StatusOK)
	})

	if rec := serve(r, http.MethodGet, "/current", ""); rec.Body.String() != "false" {
		t.Errorf("CurrentUser found a caller: %s", rec.Body)
	}
	wantStatus(t, serve(r, http.MethodGet, "/must", ""), http.StatusInternalServerError)
}
