// Package servertest builds the real router for a test: server.NewRouter,
// with every middleware and every route, as main builds it, on the test
// database, and with fakes for what is outside the app: Redis
// (miniredis), the Gemini Files API and the AI model (package aitest), the
// emails and Google sign-in.
//
// Only external test packages (package server_test, workspace_test, …) can
// import it. It imports server, which imports every feature package, so an
// internal test of one of them that imported it would make an import cycle.
//
//	srv := servertest.New(t, servertest.Options{})
//	owner, token := srv.User(t)
//	res := testutil.Do(t, srv, http.MethodPost, "/api/v1/workspaces", token, `{"name":"Biology"}`)
//	testutil.MustStatus(t, res, http.StatusCreated)
package servertest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/health"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/ws"
)

// Origin is the frontend that the server lets in (CORS), and the start of
// the links in its emails.
const Origin = "http://localhost:5173"

// Version is the build's version that the router gets (GET /health shows it).
const Version = "v0.0.0-test"

// ContactInbox is CONTACT_TO_EMAIL: the inbox that gets the messages of the
// contact form, in the Mailbox.
const ContactInbox = "contact-inbox@example.com"

// maxAICalls is how many AI calls the app makes at the same time, as main's
// constant of the same name sets it.
const maxAICalls = 3

// Options change what New builds. The zero Options is the app as main
// builds it, on the test database, with the rate limits off.
type Options struct {
	// RateLimit turns the rate limits on (RATE_LIMIT_ENABLED=true), counted
	// on the server's miniredis. When it is off, no limit counts anything:
	// neither the middleware's, nor the ones the question service counts
	// itself ("ai-generate", "ai-regenerate", "export").
	RateLimit bool
	// NoDatabase builds the router without Postgres, so that the test runs
	// without TEST_DATABASE_URL too. Only the requests that the app refuses
	// before they reach the database work: any other panics, and the router
	// answers 500. No Processor runs.
	NoDatabase bool
	// NoProcessor leaves the Processor out: uploaded files stay pending, and
	// the AI features get no Gemini copies of them.
	NoProcessor bool
	// MaxUploadMB is MAX_UPLOAD_MB. 0 means 1, so that a file too large for
	// the server is still small for a test.
	MaxUploadMB int64
	// Logger gets the app's logs. nil drops them.
	Logger *slog.Logger
	// Change, if it is not nil, may change the Deps just before the router
	// is built.
	Change func(*server.Deps)
}

// Server is the router that New built, with what a test needs to look
// inside the app. testutil.Do sends requests to it.
type Server struct {
	Router *gin.Engine
	Config *config.Config
	Tokens *auth.TokenManager
	// Pool is the test database (testutil.DB); nil with NoDatabase.
	Pool *pgxpool.Pool
	// Files is the storage of the uploaded files: a folder that is deleted
	// when the test ends.
	Files *storage.LocalStorage
	// Redis is behind the blocklist, the reset tokens, the rate limits and
	// the locks.
	Redis *miniredis.Miniredis
	// Gemini is the Processor's fake Gemini Files API.
	Gemini *aitest.FakeFileStore
	// AI is the fake AI model. Set its answers before the requests that use
	// them.
	AI *aitest.FakeGenerator
	// Mail keeps every email the app sends.
	Mail *Mailbox
	// Google is the fake Google sign-in.
	Google *Google
	// Background runs the emails that requests start, as in main. New waits
	// for it when the test ends, so no email is still on its way then.
	Background *background.Jobs
	// Hub holds the WebSockets that the test opens. New closes them all
	// when the test ends, and waits for them, as main does when it stops.
	Hub *ws.Hub

	listenOnce sync.Once
	listener   *httptest.Server // the real server of URL; nil until then
}

// New builds the server. What it starts stops, and what it makes is
// deleted, when the test ends. Unless opts.NoDatabase is set, it skips the
// test without TEST_DATABASE_URL, as testutil.DB does.
func New(t testing.TB, opts Options) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	s := &Server{
		Gemini: &aitest.FakeFileStore{},
		AI:     &aitest.FakeGenerator{},
		Mail:   &Mailbox{},
		Google: &Google{},
	}
	if !opts.NoDatabase {
		s.Pool = testutil.DB(t)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	maxUploadMB := opts.MaxUploadMB
	if maxUploadMB == 0 {
		maxUploadMB = 1
	}

	// The folder comes before the Processor. When the test ends, what it
	// set up last is undone first: so the folder is deleted after the
	// Processor has stopped reading its files. Windows cannot delete a file
	// that is still open.
	dir := t.TempDir()
	files, err := storage.NewLocalStorage(dir)
	if err != nil {
		t.Fatalf("servertest: %v", err)
	}
	s.Files = files
	s.Redis = miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: s.Redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	// After Redis in this list, so the jobs are waited for before Redis
	// stops: a reset link needs it.
	s.Background = &background.Jobs{}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Background.Wait(ctx); err != nil {
			t.Errorf("servertest: the background jobs did not end in 10 seconds: %v", err)
		}
	})
	// After Redis in this list too, so the sockets end before Redis stops:
	// their session checks ask it.
	s.Hub = ws.NewHub(ws.DefaultMaxConnsPerUser, ws.DefaultMaxConns, logger)
	t.Cleanup(func() {
		// The AI answers first, as main stops them, while the database is
		// still there for their saves.
		if _, err := s.Hub.StopWork(5*time.Second, 5*time.Second); err != nil {
			t.Errorf("servertest: the AI answers did not end: %v", err)
		}
		s.Hub.CloseAll(websocket.StatusGoingAway, ws.ReasonRestarting)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Hub.Wait(ctx); err != nil {
			t.Errorf("servertest: the WebSockets did not end in 10 seconds: %v", err)
		}
	})

	// The settings of config.Load's defaults, but for the ones a test needs
	// otherwise. The two secrets are made, not written out, so that gosec
	// does not take them for real ones (G101).
	s.Config = &config.Config{
		AppEnv:            "test",
		JWTAccessSecret:   strings.Repeat("a", 40),
		JWTRefreshSecret:  strings.Repeat("b", 40),
		JWTAccessTTL:      15 * time.Minute,
		JWTRefreshTTL:     7 * 24 * time.Hour,
		PasswordResetTTL:  30 * time.Minute,
		FrontendURL:       Origin,
		AllowedOrigins:    []string{Origin},
		RateLimitEnabled:  opts.RateLimit,
		GeminiModel:       "gemini-3.1-flash-lite",
		AIWorkers:         2,
		MailFromName:      "Studya",
		ContactToEmail:    ContactInbox,
		UploadDir:         dir,
		MaxUploadMB:       maxUploadMB,
		WSMaxConnsPerUser: ws.DefaultMaxConnsPerUser,
		WSMaxConns:        ws.DefaultMaxConns,
		WSSessionCheck:    60 * time.Second,
		// As in development, so that the route lists of the tests have it.
		SwaggerEnabled: true,
	}
	s.Tokens = auth.NewTokenManager(s.Config)

	d := server.Deps{
		Config: s.Config,
		Logger: logger,
		// Queries with no database behind it still makes NewRouter register
		// every route, for NoDatabase.
		Queries:    db.New(nil),
		Tokens:     s.Tokens,
		Blocklist:  auth.NewRedisBlocklist(rdb),
		ResetStore: auth.NewRedisResetStore(rdb),
		Limiter:    redis_rate.NewLimiter(rdb),
		Mailer:     s.Mail,
		Google:     s.Google,
		Storage:    files,
		AI:         ai.WithConcurrencyLimit(s.AI, maxAICalls),
		Redis:      rdb,
		HealthChecks: map[string]health.Checker{
			"redis": func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		},
		Version:    Version,
		Background: s.Background,
		Hub:        s.Hub,
	}
	if s.Pool != nil {
		d.DB, d.Queries = s.Pool, db.New(s.Pool)
		d.HealthChecks["database"] = s.Pool.Ping
		if !opts.NoProcessor {
			d.Processor = startProcessor(t, s.Pool, files, s.Gemini, logger, s.Config.AIWorkers)
		}
	}
	if opts.Change != nil {
		opts.Change(&d)
	}
	if d.Hub != nil {
		s.Hub = d.Hub // Change may give the router a hub of its own
	}
	s.Router = server.NewRouter(d)
	return s
}

// URL starts a real HTTP server on the router, once, and returns its base
// URL, such as http://127.0.0.1:52000: a WebSocket needs a real connection,
// which testutil.Do cannot give. The server stops when the test ends.
func (s *Server) URL(t testing.TB) string {
	t.Helper()
	s.listenOnce.Do(func() {
		s.listener = httptest.NewServer(s.Router)
		t.Cleanup(s.listener.Close)
	})
	return s.listener.URL
}

// Socket opens a WebSocket to GET /chat with the query (such as
// "?ticket=…"), as a page of Origin does; header may add to the handshake's
// headers (an Authorization header, another Origin). The socket is dropped
// when the test ends, if it is still open.
func (s *Server) Socket(t testing.TB, query string, header http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	h := http.Header{"Origin": {Origin}}
	for k, v := range header {
		h[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel() // it bounds the handshake only
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.URL(t), "http")+"/chat"+query, &websocket.DialOptions{HTTPHeader: h})
	if conn != nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, resp, err
}

// ServeHTTP sends the request to the router.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Router.ServeHTTP(w, r)
}

// Token signs userID in: it returns an access token for them from the
// server's own TokenManager, the kind of token that POST /auth/login gives.
// It needs no password, writes nothing, and no rate limit counts it, so it
// works with NoDatabase too.
func (s *Server) Token(t testing.TB, userID int64) string {
	t.Helper()
	pair, err := s.Tokens.Issue(userID)
	if err != nil {
		t.Fatalf("servertest: issue a token for user %d: %v", userID, err)
	}
	return pair.AccessToken
}

// User makes a user on the test database with testutil.NewUser, so they
// are deleted when the test ends, and returns them with an access token.
func (s *Server) User(t testing.TB, change ...func(*db.User)) (db.User, string) {
	t.Helper()
	if s.Pool == nil {
		t.Fatal("servertest: User needs the database, and this server has none (NoDatabase)")
	}
	u := testutil.NewUser(t, s.Pool, change...)
	return u, s.Token(t, u.ID)
}

// Login signs in through POST /api/v1/auth/login, as the frontend does, and
// returns the access token. The user needs a password: make them with
// testutil.WithPassword. Use Token instead, unless the test is about signing
// in: a login writes the user's row, and with RateLimit on, it counts
// against the login limit, 5 a minute.
func (s *Server) Login(t testing.TB, email, password string) string {
	t.Helper()
	res := testutil.MustOK(t, testutil.Do(t, s, http.MethodPost, "/api/v1/auth/login", "",
		auth.LoginRequest{Email: email, Password: password}))
	return testutil.Data[auth.AuthResponse](t, res).Tokens.AccessToken
}

// Upload sends content as the file name to POST
// /api/v1/resources/upload?workspaceId=, as the frontend sends a file: the
// form field "file" of a multipart body.
func (s *Server) Upload(t testing.TB, token string, workspaceID int64, name, content string) testutil.Result {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", name)
	if err == nil {
		_, err = io.WriteString(part, content)
	}
	if err == nil {
		err = form.Close()
	}
	if err != nil {
		t.Fatalf("servertest: build the form for %s: %v", name, err)
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/resources/upload?workspaceId=%d", workspaceID), &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return testutil.Send(t, s, req)
}

// WaitProcessed polls GET /api/v1/resources/:id/content, as the frontend
// does, until the Processor is done with the file: its text is read, or
// cannot be read, and it has its Gemini copy (aiReady). It returns that
// last answer. After 10 seconds, it stops the test: so it cannot be used
// with NoProcessor, nor for a file whose copy fails.
func (s *Server) WaitProcessed(t testing.TB, token string, resourceID int64) resource.ContentResponse {
	t.Helper()
	path := fmt.Sprintf("/api/v1/resources/%d/content", resourceID)
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := testutil.Data[resource.ContentResponse](t, testutil.MustOK(t, testutil.Do(t, s, http.MethodGet, path, token, nil)))
		if got.ExtractionStatus != "pending" && got.ExtractionStatus != "processing" && got.AIReady {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("servertest: resource %d is not processed after 10 seconds: %+v", resourceID, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startProcessor starts the Processor on the pool, without its sweeper, and
// stops it when the test ends.
func startProcessor(t testing.TB, pool *pgxpool.Pool, files storage.Storage, gemini ai.FileStore, logger *slog.Logger, workers int) *resource.Processor {
	t.Helper()
	proc := resource.NewProcessor(noSweep{resource.NewRepository(pool)}, files, gemini, logger, workers)
	proc.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := proc.Stop(ctx); err != nil {
			t.Errorf("servertest: the Processor did not stop in 10 seconds: %v", err)
		}
	})
	return proc
}

// noSweep is the real repository without the sweeper's two queries. They
// look at every row of the table, and the test database may be the
// developer's own, with the tests of other packages running at the same
// time. Without them, the Processor works only on the files that this
// server's uploads put in its queue.
type noSweep struct{ resource.Repositories }

func (noSweep) ResetStuck(context.Context, time.Time) (int64, error) { return 0, nil }

func (noSweep) ListToProcess(context.Context, bool, time.Time, int32) ([]int64, error) {
	return nil, nil
}
