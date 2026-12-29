package server

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/contact"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/docs"
	"github.com/aytan04/studya/internal/flashcard"
	"github.com/aytan04/studya/internal/health"
	"github.com/aytan04/studya/internal/invite"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/quiz"
	"github.com/aytan04/studya/internal/ratelimit"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/resourcegroup"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/settings"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
	"github.com/aytan04/studya/internal/ws"
)

// Deps is everything the HTTP layer needs. main builds it once at startup.
type Deps struct {
	Config       *config.Config
	Logger       *slog.Logger
	DB           *pgxpool.Pool // for transactions (database.WithTx), and the repositories that run them
	Queries      *db.Queries   // everything else
	Tokens       *auth.TokenManager
	Blocklist    auth.Blocklist      // revoked tokens; an interface, so tests can pass a fake or miniredis
	ResetStore   auth.ResetStore     // password reset tokens; an interface for the same reason
	Limiter      ratelimit.Limiter   // rate limit counts; an interface for the same reason
	Mailer       mail.Sender         // a mail.LogSender in development without a Brevo key
	Google       auth.GoogleVerifier // checks the access tokens of Google sign-in
	Storage      storage.Storage     // the uploaded files; an interface, so S3 can replace the folder later
	Processor    *resource.Processor // the work on new files in the background (text, Gemini copies); nil: none
	AI           ai.Generator        // the AI model, which every AI feature shares (main limits its calls at once); nil: none
	Redis        *redis.Client       // the locks of the AI generations (aigen.RedisLocker)
	HealthChecks map[string]health.Checker
	// Version is the build's version (cmd/api's version, which `make build`
	// sets from git): GET /health shows it, and so does Swagger's info.
	Version string
	// Background runs the emails that requests start; main waits for it
	// before the server stops. nil: NewRouter makes one that nobody waits for.
	Background *background.Jobs
	// Hub holds the open WebSockets; main closes them before the server
	// stops. nil: NewRouter makes one, with the limits of Config.
	Hub *ws.Hub
	// WS are the timings of the sockets. A zero field takes package ws's
	// default, SessionCheck Config's WS_SESSION_CHECK; tests make them short.
	WS ws.Options
}

// NewRouter registers the middleware and every route. Without d.Queries it
// leaves out the routes that need the database, so tests can build it without one.
func NewRouter(d Deps) *gin.Engine {
	if d.Config.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	response.UseJSONFieldNames()

	r := gin.New()
	// gin.New believes X-Forwarded-For from any address, so a client could pick
	// its own ClientIP. Believe it only from TRUSTED_PROXIES; when that is empty
	// the list is nil, which trusts no proxy. config.Load refuses entries gin
	// cannot parse, so an error here means a Config that skipped that check.
	if err := r.SetTrustedProxies(d.Config.TrustedProxies); err != nil {
		panic("server.NewRouter: TRUSTED_PROXIES: " + err.Error() + ", which config.Load refuses")
	}

	// limit builds the middleware for one rate limit (see ratelimit/limits.go).
	// With RATE_LIMIT_ENABLED=false it only calls c.Next.
	limits := ratelimit.Builder{Limiter: d.Limiter, Logger: d.Logger, Enabled: d.Config.RateLimitEnabled}
	limit := limits.For

	// Order matters. observability.Middleware comes right after RequestID: it
	// gives each request a Sentry hub of its own, tagged with the request's id
	// (and does nothing with Sentry off). GET /health gets none, so its 503s
	// never reach Sentry: an uptime checker asks it every minute, and one
	// outage would use up the quota. CORS comes next, so every answer
	// carries its headers, even a 401, 429 or 500: without them the browser
	// hides the real error from the frontend. It answers preflights itself, so
	// no rate limit counts them. Recovery turns a panic into an error (and
	// reports it to Sentry, with its stack), ErrorHandler turns that (or a
	// handler's response.Error) into a Failure body (and reports a 5xx's
	// cause), Logger logs the result. So ErrorHandler must come before
	// Recovery: Recovery only records the panic, and ErrorHandler writes the
	// 500 once Recovery returns to it. The other way round, a panic would go
	// out as an empty 200. BodyLimit and the global rate limit come last,
	// right before the routes.
	r.Use(
		middleware.RequestID(),
		exceptHealth(observability.Middleware()),
		middleware.CORS(d.Config.AllowedOrigins),
		middleware.SecurityHeaders(d.Config.IsProduction()),
		middleware.Logger(d.Logger),
		middleware.ErrorHandler(),
		middleware.Recovery(d.Logger),
		middleware.BodyLimit(middleware.DefaultBodyLimit),
		exceptHealth(limit(ratelimit.Global)),
	)
	r.NoRoute(func(c *gin.Context) {
		response.Abort(c, response.NotFound("Route not found"))
	})

	r.GET("/health", health.Handler(d.HealthChecks, d.Version, d.Config.AppEnv))

	// Swagger UI at /swagger/index.html, and the docs it shows at
	// /swagger/doc.json (internal/docs: make swagger), only with
	// SWAGGER_ENABLED. The docs are one value of package docs, made at
	// startup: their version becomes the build's. PersistAuthorization
	// keeps the token that Authorize was given when the page reloads.
	if d.Config.SwaggerEnabled {
		docs.SwaggerInfo.Version = d.Version
		r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.PersistAuthorization(true)))
	}

	api := r.Group("/api/v1")

	// protected guards every route that needs a signed-in user: each feature's
	// RegisterRoutes gets it and puts it on those routes. RequireAuth comes
	// first, since the user limit counts by the user it finds. authn shares
	// d.Blocklist with the auth service: what Logout revokes, it refuses.
	authn := auth.NewAuthenticator(d.Tokens, d.Blocklist, d.Logger)
	protected := gin.HandlersChain{authn.RequireAuth(), limit(ratelimit.User)}

	if d.Queries != nil {
		jobs := d.Background
		if jobs == nil {
			jobs = &background.Jobs{}
		}
		authService := auth.NewService(d.Queries, d.Tokens, d.Blocklist, auth.PasswordReset{
			Store:       d.ResetStore,
			Mailer:      d.Mailer,
			TTL:         d.Config.PasswordResetTTL,
			FrontendURL: d.Config.FrontendURL,
		}, d.Google, d.Logger)
		authService.SetBackground(jobs)
		auth.RegisterRoutes(api, auth.NewHandler(authService, d.Config), protected, auth.RouteLimits{
			Register:       limit(ratelimit.Register),
			Login:          limit(ratelimit.Login),
			Google:         limit(ratelimit.Google),
			Refresh:        limit(ratelimit.Refresh),
			ForgotPassword: limit(ratelimit.ForgotPassword),
			ResetPassword:  limit(ratelimit.ResetPassword),
		})
		settings.RegisterRoutes(api, settings.NewHandler(settings.NewService(settings.NewRepository(d.Queries))), protected)
		// A nil *Processor in an interface would not be nil: so only a real one.
		var copies workspace.GeminiCopies
		if d.Processor != nil {
			copies = d.Processor
		}
		workspace.RegisterRoutes(api, workspace.NewHandler(workspace.NewService(workspace.NewRepository(d.DB), d.Storage, copies, d.Logger)), protected)
		workspace.RegisterMemberRoutes(api, workspace.NewMemberHandler(workspace.NewMemberService(workspace.NewMemberRepository(d.DB))), protected)
		inviteService := invite.NewService(invite.NewRepository(d.DB), d.Mailer, d.Config.FrontendURL, d.Logger)
		inviteService.SetBackground(jobs)
		invite.RegisterRoutes(api, invite.NewHandler(inviteService), protected, limit(ratelimit.Invite))
		workbench.RegisterRoutes(api, workbench.NewHandler(workbench.NewService(workbench.NewRepository(d.DB))), protected)
		resourceService := resource.NewService(resource.NewRepository(d.DB), d.Storage, d.Processor, d.Logger, d.Config.MaxUploadBytes())
		resource.RegisterRoutes(api, resource.NewHandler(resourceService), protected, limit(ratelimit.Upload))
		// The question and flashcard services make the Gemini copies through
		// the resource service, take their locks on the same Redis, and count
		// their own limits themselves, after their checks. Both count
		// "ai-generate": one budget for a user's AI generations of both kinds.
		locks := aigen.NewRedisLocker(d.Redis, d.Logger)
		questionService := question.NewService(question.NewRepository(d.DB), resourceService, d.AI, locks, question.Limits{
			Generate:   limits.ForUser(ratelimit.AIGenerate),
			Regenerate: limits.ForUser(ratelimit.AIRegenerate),
			Export:     limits.ForUser(ratelimit.Export),
		}, d.Logger)
		question.RegisterRoutes(api, question.NewHandler(questionService), protected)
		flashcardService := flashcard.NewService(flashcard.NewRepository(d.DB), resourceService, d.AI, locks,
			flashcard.Limits{Generate: limits.ForUser(ratelimit.AIGenerate)}, d.Logger)
		flashcard.RegisterRoutes(api, flashcard.NewHandler(flashcardService), protected)
		resourcegroup.RegisterRoutes(api, resourcegroup.NewHandler(resourcegroup.NewService(resourcegroup.NewRepository(d.DB))), protected)
		// The quiz service counts its "quiz-attempt" limit itself, after its
		// check, as the question service does.
		quizService := quiz.NewService(quiz.NewRepository(d.DB), quiz.Limits{Attempt: limits.ForUser(ratelimit.QuizAttempt)})
		quiz.RegisterRoutes(api, quiz.NewHandler(quizService), protected)
		chatRepo := chat.NewRepository(d.DB)
		chat.RegisterRoutes(api, chat.NewHandler(chat.NewService(chatRepo)), protected)
		// The chat's WebSocket: POST /api/v1/chat/ws-ticket gives a ticket,
		// with which GET /chat (outside /api/v1) opens a socket. The tickets
		// live in Redis.
		hub := d.Hub
		if hub == nil {
			hub = ws.NewHub(d.Config.WSMaxConnsPerUser, d.Config.WSMaxConns, d.Logger)
		}
		// The tutor answers the chat's messages on the sockets. It makes the
		// Gemini copies through the resource service, takes its locks on the
		// same Redis, and counts its own "ai-chat" limit after its checks.
		// The hub sends its events to the sockets, and runs its answers.
		tutor := chat.NewTutor(chatRepo, resourceService, d.AI, locks, limits.ForUser(ratelimit.AIChat), hub, d.Logger)
		wsOptions := d.WS
		if wsOptions.SessionCheck == 0 {
			wsOptions.SessionCheck = d.Config.WSSessionCheck
		}
		socket := ws.NewHandler(ws.Deps{
			Tickets:   ws.NewRedisTickets(d.Redis),
			Auth:      authn,
			Blocklist: d.Blocklist,
			Hub:       hub,
			Handlers:  chat.SocketHandlers(tutor, hub, d.Logger),
			Origins:   d.Config.AllowedOrigins,
			Options:   wsOptions,
			Logger:    d.Logger,
		})
		ws.RegisterRoutes(r, api, socket, protected, limit(ratelimit.WSTicket), limit(ratelimit.WSConnect))
		// The public contact form: no sign-in, a limit of its own by IP. The
		// service saves each message, then emails it to CONTACT_TO_EMAIL on
		// jobs, as auth and invite send their emails.
		contactService := contact.NewService(contact.NewRepository(d.DB), d.Mailer, d.Config.ContactToEmail, d.Logger)
		contactService.SetBackground(jobs)
		contact.RegisterRoutes(api, contact.NewHandler(contactService), limit(ratelimit.Contact))
	}

	return r
}

// exceptHealth runs h on every request but GET /health, which uptime checkers
// call often.
func exceptHealth(h gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet && c.FullPath() == "/health" {
			return
		}
		h(c)
	}
}
