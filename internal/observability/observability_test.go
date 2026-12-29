package observability_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/observability/sentrytest"
)

// Without SENTRY_DSN, Sentry stays off, and every function does nothing:
// the middleware only calls the next handler, and nothing is reported.
func TestOffWithoutDSN(t *testing.T) {
	if err := observability.Init(&config.Config{AppEnv: "development"}, "studya@test"); err != nil {
		t.Fatalf("Init = %v, want nil", err)
	}
	if observability.Enabled() {
		t.Fatal("Sentry is on without a DSN")
	}
	ran := false
	r := gin.New()
	r.Use(observability.Middleware())
	r.GET("/x", func(c *gin.Context) {
		ran = true
		if sentry.GetHubFromContext(c.Request.Context()) != nil {
			t.Error("the request has a Sentry hub with Sentry off")
		}
		observability.RequestError(c, http.StatusInternalServerError, errors.New("boom"))
		observability.RequestPanic(c, "boom")
		observability.SetUser(c.Request.Context(), 42)
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !ran || rec.Code != http.StatusNoContent {
		t.Errorf("the handler ran: %v, status %d", ran, rec.Code)
	}
	ctx := context.Background()
	observability.Panic(ctx, observability.ComponentProcessor, "boom")
	observability.MailFailure(ctx, "send the invite email", errors.New("boom"))
	observability.Misconfigured(ctx, observability.ComponentChat, ai.ErrBadAPIKey)
	if !observability.Flush(0) {
		t.Error("Flush = false with Sentry off")
	}
	// The hub has only the SDK's no-op client, which drops everything.
	if sentry.CurrentHub().Client().IsEnabled() {
		t.Error("a Sentry client is on without a DSN: it could send")
	}
}

// A DSN that Sentry cannot read stops the server at startup.
func TestInitWithABadDSN(t *testing.T) {
	err := observability.Init(&config.Config{SentryDSN: "not a dsn"}, "studya@test")
	if err == nil || !strings.HasPrefix(err.Error(), "start sentry: ") {
		t.Errorf("Init = %v, want start sentry: …", err)
	}
	if observability.Enabled() {
		t.Error("Sentry is on after a DSN it cannot read")
	}
}

func TestClientOptions(t *testing.T) {
	cfg := &config.Config{AppEnv: "production", SentryDSN: "https://public@sentry.example/1"}
	o := observability.ClientOptions(cfg, "studya@abc")
	if o.Dsn != cfg.SentryDSN || o.Environment != "production" || o.Release != "studya@abc" ||
		!o.AttachStacktrace || o.BeforeSend == nil || o.BeforeSendTransaction == nil {
		t.Errorf("options = %+v", o)
	}
	// Nothing of the user's is collected.
	dc := o.DataCollection
	if dc == nil || !dc.UserInfo.IsSet || dc.UserInfo.Value || dc.HTTPBodies == nil || len(dc.HTTPBodies) != 0 ||
		dc.Cookies == nil || dc.Cookies.Mode != sentry.CollectionOff || dc.QueryParams == nil || dc.QueryParams.Mode != sentry.CollectionOff {
		t.Errorf("data collection = %+v", dc)
	}
	// No tracing by default: a free plan has a small quota for it.
	if o.EnableTracing || o.TracesSampleRate != 0 {
		t.Errorf("tracing %v at %v, want off", o.EnableTracing, o.TracesSampleRate)
	}
	cfg.SentryTracesSampleRate = 0.2
	if o := observability.ClientOptions(cfg, "x"); !o.EnableTracing || o.TracesSampleRate != 0.2 {
		t.Errorf("SENTRY_TRACES_SAMPLE_RATE=0.2: tracing %v at %v", o.EnableTracing, o.TracesSampleRate)
	}
}

func TestRelease(t *testing.T) {
	for version, want := range map[string]string{"v1.2.0": "studya@v1.2.0", "dc9e55b": "studya@dc9e55b", "dev": "studya@dev"} {
		if got := observability.Release(version); got != want {
			t.Errorf("Release(%q) = %q, want %q", version, got, want)
		}
	}
}

// newRouter serves the requests of these tests with the middleware that
// the app has around them: RequestID, then Sentry's.
func newRouter(t *testing.T, routes func(r *gin.Engine)) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.RequestID(), observability.Middleware())
	routes(r)
	return r
}

// get sends a GET for path to r, with the request id id.
func get(r http.Handler, path, id string) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Request-ID", id)
	r.ServeHTTP(httptest.NewRecorder(), req)
}

// The cause of a 5xx goes to Sentry with the request's tags: its id, the
// route's pattern (never the path with its ids), the method and the status;
// its user by id only; and a fingerprint of route and cause type.
func TestRequestError(t *testing.T) {
	events := sentrytest.Start(t)
	cause := errors.New("connection refused")
	r := newRouter(t, func(r *gin.Engine) {
		r.GET("/quizzes/:id", func(c *gin.Context) {
			observability.SetUser(c.Request.Context(), 42)
			observability.RequestError(c, http.StatusBadGateway, fmt.Errorf("get quiz: %w", cause))
		})
	})

	get(r, "/quizzes/7", "req-1")

	e := events.One(t)
	wantTags := map[string]string{"request_id": "req-1", "route": "/quizzes/:id", "method": "GET", "status": "502"}
	if !reflect.DeepEqual(e.Tags, wantTags) {
		t.Errorf("tags = %v, want %v", e.Tags, wantTags)
	}
	if e.User.ID != "42" || e.User.Email != "" || e.User.IPAddress != "" {
		t.Errorf("user = %+v, want the id 42 only", e.User)
	}
	if got := e.Exception[len(e.Exception)-1].Value; got != "get quiz: connection refused" {
		t.Errorf("exception = %q", got)
	}
	if want := []string{"GET /quizzes/:id", "*errors.errorString"}; !reflect.DeepEqual(e.Fingerprint, want) {
		t.Errorf("fingerprint = %v, want %v", e.Fingerprint, want)
	}
	if e.Request == nil || e.Request.URL != "http://example.com/quizzes/7" || e.Request.Method != http.MethodGet {
		t.Errorf("request = %+v", e.Request)
	}
}

// A request that Middleware left out (the router leaves out GET /health)
// has no hub, and reports nothing.
func TestARequestWithoutAHubReportsNothing(t *testing.T) {
	events := sentrytest.Start(t)
	r := gin.New()
	r.GET("/health", func(c *gin.Context) {
		observability.RequestError(c, http.StatusServiceUnavailable, errors.New("database: connection refused"))
		observability.RequestPanic(c, "boom")
	})
	get(r, "/health", "id")
	events.None(t)
}

// A status below 500, and the AI's own rate limits and outages, are not
// reported: they are no fault of this server.
func TestRequestErrorSkips(t *testing.T) {
	events := sentrytest.Start(t)
	for _, tt := range []struct {
		status int
		err    error
	}{
		{http.StatusBadRequest, errors.New("bad body")},
		{http.StatusNotFound, errors.New("no such quiz")},
		{http.StatusTooManyRequests, ai.ErrRateLimited},
		{http.StatusServiceUnavailable, ai.ErrRateLimited},
		{http.StatusServiceUnavailable, fmt.Errorf("generate: %w", ai.ErrUnavailable)},
		{http.StatusInternalServerError, nil},
	} {
		r := newRouter(t, func(r *gin.Engine) {
			r.GET("/x", func(c *gin.Context) { observability.RequestError(c, tt.status, tt.err) })
		})
		get(r, "/x", "id")
	}
	events.None(t)
}

// Each request has a hub of its own: what one sets never reaches another.
func TestEachRequestHasItsOwnHub(t *testing.T) {
	events := sentrytest.Start(t)
	r := newRouter(t, func(r *gin.Engine) {
		r.GET("/a", func(c *gin.Context) {
			observability.SetUser(c.Request.Context(), 1)
			sentry.GetHubFromContext(c.Request.Context()).Scope().SetTag("only_a", "yes")
			observability.RequestError(c, http.StatusInternalServerError, errors.New("a"))
		})
		r.GET("/b", func(c *gin.Context) {
			observability.RequestError(c, http.StatusInternalServerError, errors.New("b"))
		})
	})

	get(r, "/a", "id-a")
	get(r, "/b", "id-b")

	got := events.Events()
	if len(got) != 2 {
		t.Fatalf("%d events, want 2", len(got))
	}
	b := got[1]
	if b.Tags["only_a"] != "" || b.User.ID != "" || b.Tags["request_id"] != "id-b" || b.Tags["route"] != "/b" {
		t.Errorf("the second request's event has tags %v and user %+v", b.Tags, b.User)
	}
	if got[0].Tags["only_a"] != "yes" || got[0].User.ID != "1" {
		t.Errorf("the first request's event has tags %v and user %+v", got[0].Tags, got[0].User)
	}
}

// A report's tags and fingerprint stay on the report: the next report of
// the same request (its email, after its 500) does not get them.
func TestAReportKeepsItsTagsToItself(t *testing.T) {
	events := sentrytest.Start(t)
	r := newRouter(t, func(r *gin.Engine) {
		r.POST("/x", func(c *gin.Context) {
			observability.RequestError(c, http.StatusInternalServerError, errors.New("the request failed"))
			observability.MailFailure(c.Request.Context(), "send the invite email", errors.New("the email failed"))
		})
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/x", nil))

	got := events.Events()
	if len(got) != 2 {
		t.Fatalf("%d events, want 2", len(got))
	}
	if mail := got[1]; mail.Tags["status"] != "" || mail.Fingerprint != nil || mail.Tags["route"] != "/x" {
		t.Errorf("the email's event has tags %v and fingerprint %v", mail.Tags, mail.Fingerprint)
	}
}

// The hub keeps no copy of the request's body: the handler reads all of it,
// and the event has none.
func TestTheBodyStaysOut(t *testing.T) {
	events := sentrytest.Start(t)
	var read string
	r := newRouter(t, func(r *gin.Engine) {
		r.POST("/x", func(c *gin.Context) {
			b, _ := io.ReadAll(c.Request.Body)
			read = string(b)
			observability.RequestError(c, http.StatusInternalServerError, errors.New("boom"))
		})
	})
	req := httptest.NewRequest(http.MethodPost, "/x?ticket=abc", strings.NewReader(`{"password":"hunter2"}`))
	req.Header.Set("Authorization", "Bearer x")
	r.ServeHTTP(httptest.NewRecorder(), req)

	if read != `{"password":"hunter2"}` {
		t.Errorf("the handler read %q", read)
	}
	e := events.One(t)
	if e.Request.Data != "" || e.Request.QueryString != "" || e.Request.Headers["Authorization"] != "" {
		t.Errorf("the event's request = %+v", e.Request)
	}
}

// The work that a request starts runs in goroutines of its own (its
// emails, its socket's messages), and each reports with the request's ctx.
// Each report must keep its own tags: sentry-go's hub is not safe for
// goroutines that share it, so each report gets a clone.
func TestReportsFromGoroutinesDoNotMix(t *testing.T) {
	events := sentrytest.Start(t)
	const n = 50
	r := newRouter(t, func(r *gin.Engine) {
		r.POST("/x", func(c *gin.Context) {
			ctx := context.WithoutCancel(c.Request.Context())
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					<-start
					observability.MailFailure(ctx, fmt.Sprintf("email %d", i), fmt.Errorf("error %d", i))
				})
			}
			close(start)
			wg.Wait()
		})
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/x", nil))

	got := events.Events()
	if len(got) != n {
		t.Fatalf("%d events, want %d", len(got), n)
	}
	mixed := 0
	for _, e := range got {
		var i int
		if _, err := fmt.Sscanf(e.Tags["email"], "email %d", &i); err != nil || lastValue(e) != fmt.Sprintf("error %d", i) {
			mixed++
		}
	}
	if mixed > 0 {
		t.Errorf("%d of %d events have the tags of another report", mixed, n)
	}
}

// lastValue is the outermost exception of e: the error that was reported.
func lastValue(e *sentry.Event) string {
	if len(e.Exception) == 0 {
		return e.Message
	}
	return e.Exception[len(e.Exception)-1].Value
}

// A panic in a request goes with its stack, at level fatal.
func TestRequestPanic(t *testing.T) {
	events := sentrytest.Start(t)
	r := newRouter(t, func(r *gin.Engine) {
		r.GET("/boom", func(c *gin.Context) {
			defer func() {
				if rec := recover(); rec != nil {
					observability.RequestPanic(c, rec)
				}
			}()
			panicInAHandler()
		})
	})

	get(r, "/boom", "req-9")

	e := events.One(t)
	if e.Level != sentry.LevelFatal || e.Tags["status"] != "500" || e.Tags["route"] != "/boom" || e.Tags["request_id"] != "req-9" {
		t.Errorf("level %q, tags %v", e.Level, e.Tags)
	}
	wantFrame(t, e, "panicInAHandler")
}

func panicInAHandler() { panic(errors.New("a bug in a handler")) }

// wantFrame fails the test unless the event's stack has a frame of the
// function fn: the stack is where the panic came from.
func wantFrame(t *testing.T, e *sentry.Event, fn string) {
	t.Helper()
	var stacks []*sentry.Stacktrace
	for _, x := range e.Exception {
		stacks = append(stacks, x.Stacktrace)
	}
	for _, th := range e.Threads {
		stacks = append(stacks, th.Stacktrace)
	}
	for _, s := range stacks {
		for _, f := range s.Frames {
			if strings.HasSuffix(f.Function, fn) {
				return
			}
		}
	}
	t.Errorf("no frame of %s in the event's stacks", fn)
}

// Background work reports its panics with its component, on a hub of its
// own; work that a request started, on that request's hub, with its tags.
func TestPanic(t *testing.T) {
	events := sentrytest.Start(t)
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				observability.Panic(context.Background(), observability.ComponentProcessor, rec)
			}
		}()
		panicInTheProcessor()
	}()

	e := events.One(t)
	if e.Level != sentry.LevelFatal || e.Tags["component"] != "processor" || e.Message != "the disk driver panicked" {
		t.Errorf("level %q, tags %v, message %q", e.Level, e.Tags, e.Message)
	}
	wantFrame(t, e, "panicInTheProcessor")

	// The email of a request: the request's tags come along.
	r := newRouter(t, func(r *gin.Engine) {
		r.POST("/invites", func(c *gin.Context) {
			observability.Panic(context.WithoutCancel(c.Request.Context()), observability.ComponentEmail, "boom")
		})
	})
	req := httptest.NewRequest(http.MethodPost, "/invites", nil)
	req.Header.Set("X-Request-ID", "req-5")
	r.ServeHTTP(httptest.NewRecorder(), req)
	all := events.Events()
	if len(all) != 2 {
		t.Fatalf("%d events, want 2", len(all))
	}
	if tags := all[1].Tags; tags["component"] != "email" || tags["route"] != "/invites" || tags["request_id"] != "req-5" {
		t.Errorf("the email's panic has tags %v", tags)
	}
}

func panicInTheProcessor() { panic("the disk driver panicked") }

// An email that could not be sent is a warning, with its name, and no
// address in its text.
func TestMailFailure(t *testing.T) {
	events := sentrytest.Start(t)
	observability.MailFailure(context.Background(), "send the invite email",
		errors.New(`brevo answered 400 Bad Request: {"message":"invalid email ana@example.com"}`))
	observability.MailFailure(context.Background(), "nothing", nil)

	e := events.One(t)
	if e.Level != sentry.LevelWarning || e.Tags["component"] != "email" || e.Tags["email"] != "send the invite email" {
		t.Errorf("level %q, tags %v", e.Level, e.Tags)
	}
	if got := e.Exception[len(e.Exception)-1].Value; got != `brevo answered 400 Bad Request: {"message":"invalid email [email]"}` {
		t.Errorf("exception = %q", got)
	}
}

// Only AI settings that Gemini refuses are reported from background work.
func TestMisconfigured(t *testing.T) {
	events := sentrytest.Start(t)
	ctx := context.Background()
	observability.Misconfigured(ctx, observability.ComponentProcessor, fmt.Errorf("upload: %w", ai.ErrBadAPIKey))
	observability.Misconfigured(ctx, observability.ComponentChat, ai.ErrBadModel)
	for _, err := range []error{ai.ErrRateLimited, ai.ErrUnavailable, ai.ErrInvalidOutput, errors.New("disk full"), nil} {
		observability.Misconfigured(ctx, observability.ComponentChat, err)
	}

	got := events.Events()
	if len(got) != 2 {
		t.Fatalf("%d events, want 2 (the key and the model)", len(got))
	}
	if got[0].Tags["component"] != "processor" || got[1].Tags["component"] != "chat" {
		t.Errorf("components %q and %q", got[0].Tags["component"], got[1].Tags["component"])
	}
}

// With SENTRY_TRACES_SAMPLE_RATE above 0, each request is a transaction,
// named by its route.
func TestTracing(t *testing.T) {
	tr := &sentrytest.Transport{}
	opts := observability.ClientOptions(&config.Config{AppEnv: "test", SentryDSN: "https://public@sentry.invalid/1", SentryTracesSampleRate: 1}, "studya@test")
	opts.Transport = tr
	if err := observability.Start(opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observability.Stop)
	r := newRouter(t, func(r *gin.Engine) {
		r.GET("/quizzes/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	})

	get(r, "/quizzes/7?ticket=abc", "req-1")

	e := tr.One(t)
	if e.Type != "transaction" || e.Transaction != "GET /quizzes/:id" {
		t.Errorf("type %q, transaction %q", e.Type, e.Transaction)
	}
	if status := fmt.Sprint(e.Contexts["trace"]["status"]); status != "ok" {
		t.Errorf("the transaction's status is %q, want ok (the answer was 200)", status)
	}
	if e.Request != nil && e.Request.QueryString != "" {
		t.Errorf("the transaction kept the query %q", e.Request.QueryString)
	}

	// The requests that no route matched (scanners try many paths) add up
	// as one transaction, without a route tag.
	get(r, "/wp-login.php", "req-2")
	if all := tr.Events(); len(all) != 2 || all[1].Transaction != "GET (no route)" {
		t.Errorf("%d transactions; the last one: %+v", len(all), all[len(all)-1])
	} else if route, ok := all[1].Tags["route"]; ok {
		t.Errorf("the transaction has the route tag %q, want none", route)
	}

	// A WebSocket stays open for hours: it is no transaction.
	req := httptest.NewRequest(http.MethodGet, "/quizzes/8", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	r.ServeHTTP(httptest.NewRecorder(), req)
	if n := len(tr.Events()); n != 2 {
		t.Errorf("%d transactions after a WebSocket, want still 2", n)
	}
}

// With the rate at 0 (the default), no request is a transaction.
func TestNoTracingByDefault(t *testing.T) {
	events := sentrytest.Start(t)
	r := newRouter(t, func(r *gin.Engine) {
		r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	})
	get(r, "/x", "id")
	events.None(t)
}
