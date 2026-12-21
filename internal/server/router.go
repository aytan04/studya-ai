package server

import (
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/health"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

// Deps is everything the HTTP layer needs. main builds it once at startup.
type Deps struct {
	Config       *config.Config
	Logger       *slog.Logger
	DB           *pgxpool.Pool // for transactions: database.WithTx
	Queries      *db.Queries   // everything else
	Tokens       *auth.TokenManager
	Blocklist    auth.Blocklist      // revoked tokens; an interface, so tests can pass a fake or miniredis
	ResetStore   auth.ResetStore     // password reset tokens; an interface for the same reason
	Mailer       mail.Sender         // a mail.LogSender in development without a Brevo key
	Google       auth.GoogleVerifier // checks the access tokens of Google sign-in
	Redis        *redis.Client
	HealthChecks map[string]health.Checker
}

// NewRouter registers the middleware and every route. Without d.Queries it
// leaves out the routes that need the database, so tests can build it without one.
func NewRouter(d Deps) *gin.Engine {
	if d.Config.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	response.UseJSONFieldNames()

	r := gin.New()
	// Order matters: Recovery turns a panic into an error, ErrorHandler turns
	// that (or a handler's response.Error) into a Failure body, Logger logs the result.
	r.Use(
		middleware.RequestID(),
		middleware.Logger(d.Logger),
		middleware.ErrorHandler(),
		middleware.Recovery(d.Logger),
	)
	r.NoRoute(func(c *gin.Context) {
		response.Abort(c, response.NotFound("Route not found"))
	})

	r.GET("/health", health.Handler(d.HealthChecks))

	api := r.Group("/api/v1")

	// authn guards every route that needs a signed-in user. Each feature's
	// RegisterRoutes gets it and puts authn.RequireAuth() on its routes. It
	// shares d.Blocklist with the auth service: what Logout revokes, it refuses.
	authn := auth.NewAuthenticator(d.Tokens, d.Blocklist, d.Logger)

	if d.Queries != nil {
		authService := auth.NewService(d.Queries, d.Tokens, d.Blocklist, auth.PasswordReset{
			Store:       d.ResetStore,
			Mailer:      d.Mailer,
			TTL:         d.Config.PasswordResetTTL,
			FrontendURL: d.Config.FrontendURL,
		}, d.Google, d.Logger)
		auth.RegisterRoutes(api, auth.NewHandler(authService, d.Config), authn)
	}

	return r
}
