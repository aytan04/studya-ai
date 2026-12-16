package server

import (
	"log/slog"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/health"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
)

// Deps is everything the HTTP layer needs. main builds it once at startup.
type Deps struct {
	Config       *config.Config
	Logger       *slog.Logger
	DB           *pgxpool.Pool // for transactions: database.WithTx
	Queries      *db.Queries   // everything else
	Redis        *redis.Client
	HealthChecks map[string]health.Checker
}

// NewRouter registers the middleware and every route.
func NewRouter(d Deps) *gin.Engine {
	if d.Config.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	// Validation errors name a field the way the JSON body does ("email", not "Email").
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(jsonFieldName)
	}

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

	tokens := auth.NewTokenManager(auth.TokenConfig{
		AccessSecret:  d.Config.JWTAccessSecret,
		RefreshSecret: d.Config.JWTRefreshSecret,
		AccessTTL:     d.Config.JWTAccessTTL,
		RefreshTTL:    d.Config.JWTRefreshTTL,
	})
	requireAuth := auth.RequireAuth(tokens)

	api := r.Group("/api/v1")

	authRoutes := api.Group("/auth")
	authHandler := auth.NewHandler(
		auth.NewService(user.NewRepository(d.Queries), auth.NewBcryptHasher(bcrypt.DefaultCost), tokens),
		auth.CookieConfig{
			Path:   authRoutes.BasePath(),
			Domain: d.Config.CookieDomain,
			Secure: d.Config.IsProduction(),
			MaxAge: d.Config.JWTRefreshTTL,
		},
	)
	authRoutes.POST("/register", authHandler.Register)
	authRoutes.POST("/login", authHandler.Login)
	authRoutes.POST("/refresh", authHandler.Refresh)
	authRoutes.POST("/logout", authHandler.Logout)
	authRoutes.GET("/me", requireAuth, authHandler.Me)

	return r
}

// jsonFieldName names a struct field by its json tag, for validation errors.
func jsonFieldName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "-" {
		return ""
	}
	return name
}
