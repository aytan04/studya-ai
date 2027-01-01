package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/go-redis/redis_rate/v10"
	"github.com/joho/godotenv"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/fakeai"
	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/health"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/ws"
)

// maxAICalls is how many AI calls the whole server makes at the same time,
// for every feature together. The free tier allows only a few requests a
// minute, and one answer may take many seconds.
const maxAICalls = 3

// version is the version of this build. `make build` sets it from git:
//
//	go build -ldflags "-X main.version=$(git describe --tags --always)" -o bin/study ./cmd/api
//
// A build without it (go run, a plain go build) is "dev". GET /health shows
// it, and Sentry and Swagger name the build with it.
var version = "dev"

// main starts the API. The comment below is the API's general info for
// Swagger: swag reads it (make swagger), with the comment of each handler.
// The router puts the build's version in place of "dev" when it serves the
// docs.
//
//	@title						Studya API
//	@version					dev
//	@description				The API of Studya, an AI study app. Every answer is JSON in an envelope: {"success": true, "data": …} on success, and on failure {"success": false, "statusCode", "message", "errors", "path", "requestId", "timestamp"}. The chat's WebSocket (GET /chat) is described in the README.
//	@BasePath					/
//
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Type: Bearer <access token>
func main() {
	// `studya healthcheck`: the Docker image's health check (healthcheck.go).
	// It reads PORT as the server does, .env included.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		_ = godotenv.Load()
		os.Exit(healthcheck(healthURL(os.Getenv("PORT")), healthcheckTimeout, os.Stderr))
	}
	if err := run(); err != nil {
		slog.Error("server stopped with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	// .env is for local development. In production the variables come from the host.
	_ = godotenv.Load()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	logger := newLogger(cfg)
	slog.SetDefault(logger)

	// Sentry, when SENTRY_DSN is set (package observability). Its Flush is
	// the first defer, so it runs last, after the server, the jobs and the
	// processor have stopped: what they report on their way out gets there.
	if err := observability.Init(cfg, observability.Release(version)); err != nil {
		return err
	}
	defer func() {
		if !observability.Flush(2 * time.Second) {
			logger.Warn("some errors were not sent to Sentry in 2s")
		}
	}()
	if observability.Enabled() {
		logger.Info("sentry is on", "environment", cfg.AppEnv, "release", observability.Release(version),
			"traces_sample_rate", cfg.SentryTracesSampleRate)
	} else {
		logger.Info("SENTRY_DSN is not set: errors are not sent to Sentry")
	}

	// The folder for uploaded files. NewLocalStorage creates it, and fails when
	// the server cannot write there: better to stop now than at the first upload.
	uploads, err := storage.NewLocalStorage(cfg.UploadDir)
	if err != nil {
		return err
	}
	logger.Info("upload folder ready", "path", uploads.Root())

	// ctx is cancelled when you press Ctrl+C or the host sends SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.NewPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	logger.Info("connected to postgres")

	rdb, err := database.NewRedis(ctx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer rdb.Close()
	logger.Info("connected to redis")

	model, files, err := newAI(ctx, cfg, logger)
	if err != nil {
		return err
	}

	// The processor works on each uploaded file in the background. Its
	// context never ends, so Ctrl+C does not cut its jobs short: the deferred
	// Stop lets them finish first. It runs before the defers above, so the
	// database and Redis are still there for the jobs.
	processor := resource.NewProcessor(resource.NewRepository(pool), uploads, files, logger, cfg.AIWorkers)
	processor.Start(context.Background())
	defer func() {
		logger.Info("stopping the processor, waiting up to 10s for its jobs")
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := processor.Stop(stopCtx); err != nil {
			logger.Warn("the processor's jobs did not end in time; their files are taken again at the next start")
		}
	}()

	// The AI answers that the last server left half written, when it
	// crashed or was killed: failed, "interrupted". Now, and once more in
	// two minutes for the ones too young to tell (chat.Service.SweepInterrupted).
	chat.NewService(chat.NewRepository(pool)).SweepInterrupted(ctx, logger)

	// The emails that requests start (invites, reset links) run on jobs, so
	// the server can wait for them when it stops.
	jobs := &background.Jobs{}

	// The open WebSockets: closeSockets ends them when the server stops.
	hub := ws.NewHub(cfg.WSMaxConnsPerUser, cfg.WSMaxConns, logger)

	router := server.NewRouter(server.Deps{
		Config:     cfg,
		Logger:     logger,
		DB:         pool,
		Queries:    db.New(pool),
		Tokens:     auth.NewTokenManager(cfg),
		Blocklist:  auth.NewRedisBlocklist(rdb),
		ResetStore: auth.NewRedisResetStore(rdb),
		Limiter:    redis_rate.NewLimiter(rdb),
		Mailer:     mail.NewSender(cfg, logger),
		Google:     auth.NewHTTPGoogleVerifier(cfg.GoogleClientID),
		Storage:    uploads,
		Processor:  processor,
		// Every AI feature asks the model through this one Generator, so all
		// of them together make at most maxAICalls calls at the same time.
		AI:    ai.WithConcurrencyLimit(model, maxAICalls),
		Redis: rdb,
		HealthChecks: map[string]health.Checker{
			"database": pool.Ping,
			"redis":    func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		},
		Version:    version,
		Background: jobs,
		Hub:        hub,
	})
	srv := server.NewHTTPServer(cfg.Port, router)

	errCh := make(chan error, 1)
	go func() {
		logger.Info("server started", "port", cfg.Port, "env", cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// The AI answers first, while the sockets, the database and Redis are
	// all still there: an answer that ends in time reaches its student.
	stopAnswers(hub, 5*time.Second, logger)
	// The sockets next, while the database and Redis still run.
	closeSockets(hub, 5*time.Second, logger)

	logger.Info("shutting down, waiting up to 10s for open requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)

	// The last requests may have started emails that are still on their
	// way. They need the database and Redis, which the defers above close:
	// so wait for them first.
	logger.Info("waiting up to 10s for the emails being sent")
	jobsCtx, cancelJobs := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelJobs()
	if werr := jobs.Wait(jobsCtx); werr != nil {
		logger.Warn("some emails were still being sent after 10s; they may be lost")
	}
	return err
}

// stopAnswers stops the chat's AI answers when the server stops. From now
// on no new one begins; the ones being written get grace to end; the rest
// are then stopped, and saved as 'stopped' with the text they have (see
// ws.Hub.StopWork and chat.Tutor). It waits up to 5 seconds for those
// saves. An answer that does not even end then stays 'streaming', and the
// next start marks it interrupted.
func stopAnswers(hub *ws.Hub, grace time.Duration, logger *slog.Logger) {
	logger.Info("stopping the AI answers", "running", hub.Working(), "grace", grace)
	stopped, err := hub.StopWork(grace, 5*time.Second)
	if stopped > 0 {
		logger.Warn("AI answers were stopped by the shutdown", "stopped", stopped)
	}
	if err != nil {
		logger.Warn("some AI answers did not end; the next start marks them interrupted", "error", err)
	}
}

// closeSockets closes every open WebSocket with 1001 "server restarting",
// so that the frontend opens a new one, and waits up to wait for them to
// end. From then on the hub refuses new sockets with the same code.
// srv.Shutdown cannot do this: it neither closes nor waits for the
// connections that a WebSocket took over.
func closeSockets(hub *ws.Hub, wait time.Duration, logger *slog.Logger) {
	logger.Info("closing the WebSockets", "open", hub.Count(), "wait", wait)
	hub.CloseAll(websocket.StatusGoingAway, ws.ReasonRestarting)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := hub.Wait(ctx); err != nil {
		logger.Warn("some WebSockets were still closing", "open", hub.Count(), "wait", wait)
	}
}

// newAI returns the model that writes the AI answers, and the store of the
// files it reads. With AI_PROVIDER=gemini both are one Gemini client for the
// whole app; without a key it sends nothing: the Gemini steps are skipped,
// and the text of PDF and text files is extracted all the same. With
// AI_PROVIDER=fake both are package fakeai's stand-ins, which make up the
// answers and keep no files (config.Load refuses them in production).
func newAI(ctx context.Context, cfg *config.Config, logger *slog.Logger) (ai.Generator, ai.FileStore, error) {
	if cfg.AIProvider == config.AIProviderFake {
		logger.Warn("!!! AI_PROVIDER=fake: EVERY AI ANSWER IS MADE UP, and no file goes to Gemini. For development only, never for real users. !!!")
		return fakeai.NewGenerator(), fakeai.NewFileStore(), nil
	}
	gemini, err := ai.NewGemini(ctx, cfg.GeminiAPIKey, cfg.GeminiModel, logger)
	if err != nil {
		return nil, nil, err
	}
	if gemini.Configured() {
		logger.Info("gemini ready", "model", gemini.Model())
	} else {
		logger.Warn("GEMINI_API_KEY is not set: the Gemini steps are skipped, and text extraction still works")
	}
	return gemini, gemini, nil
}

func newLogger(cfg *config.Config) *slog.Logger {
	if cfg.IsProduction() {
		return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
