package auth

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// Principal is the caller an access token proves: the user, and the token
// itself, which is what logging out revokes.
type Principal struct {
	UserID    int64
	JTI       string    // the token's "jti" claim
	ExpiresAt time.Time // the token's "exp" claim, which a revocation must outlast
}

// Authenticator checks access tokens: Parse checks their signature, type and
// expiry, and the blocklist whether they were revoked.
type Authenticator struct {
	tokens    *TokenManager
	blocklist Blocklist
	logger    *slog.Logger
}

func NewAuthenticator(tokens *TokenManager, blocklist Blocklist, logger *slog.Logger) *Authenticator {
	return &Authenticator{tokens: tokens, blocklist: blocklist, logger: logger}
}

// Authenticate returns the caller rawToken, an access token, proves. Its errors
// are *response.AppError, ready to send. It knows nothing of Gin, so the
// WebSocket handshake can call it too.
func (a *Authenticator) Authenticate(ctx context.Context, rawToken string) (Principal, error) {
	claims, err := a.tokens.Parse(rawToken, TokenAccess)
	if err != nil {
		return Principal{}, invalidAccessToken(err)
	}
	userID, err := UserIDFromClaims(claims)
	if err != nil {
		return Principal{}, invalidAccessToken(err)
	}
	revoked, err := a.blocklist.IsRevoked(ctx, claims.ID)
	if err != nil {
		// Fail closed: a token that cannot be checked may have been revoked, so
		// it does not get in.
		return Principal{}, blocklistDown(ctx, a.logger, userID, err)
	}
	if revoked {
		return Principal{}, response.Unauthorized("Token has been revoked")
	}
	// Parse requires an "exp", so ExpiresAt is set.
	return Principal{UserID: userID, JTI: claims.ID, ExpiresAt: claims.ExpiresAt.UTC()}, nil
}

// invalidAccessToken is the one answer to a token Parse refuses. cause only
// goes to the log.
func invalidAccessToken(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusUnauthorized, Message: "Invalid or expired token", Err: cause}
}

// principalKey is where RequireAuth stores the Principal in gin.Context. No
// other package can make this key, so none can read or replace the value.
type principalKey struct{}

// RequireAuth only lets a request through if it carries a valid access token
// as "Authorization: Bearer <token>". Handlers behind it read the caller with
// CurrentUser or MustCurrentUser.
func (a *Authenticator) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := BearerToken(c.GetHeader("Authorization"))
		if !ok {
			response.Abort(c, response.Unauthorized("Missing or invalid Authorization header"))
			return
		}
		p, err := a.Authenticate(c.Request.Context(), token)
		if err != nil {
			_ = c.Error(err) // for the request log, which reads c.Errors: Abort only writes the body
			response.Abort(c, response.FromError(err))
			return
		}
		c.Set(principalKey{}, p)
		// Sentry names the user of this request's errors, by id only.
		observability.SetUser(c.Request.Context(), p.UserID)
		c.Next()
	}
}

// BearerToken returns the token of an Authorization header that reads
// "Bearer <token>": the scheme in any case, one space, and a token without
// spaces. RequireAuth and the WebSocket's handshake both read it so.
func BearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.Contains(token, " ") {
		return "", false
	}
	return token, true
}

// CurrentUser returns the caller RequireAuth let in. ok is false on a route
// without RequireAuth.
func CurrentUser(c *gin.Context) (Principal, bool) {
	v, _ := c.Get(principalKey{})
	p, ok := v.(Principal)
	return p, ok
}

// MustCurrentUser is CurrentUser for routes behind RequireAuth. Anywhere else it
// panics: calling it there is a bug, and Recovery answers the panic with 500.
func MustCurrentUser(c *gin.Context) Principal {
	p, ok := CurrentUser(c)
	if !ok {
		panic("auth.MustCurrentUser called on a route without RequireAuth")
	}
	return p
}
