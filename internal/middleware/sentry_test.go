package middleware

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
)

// sentryRouter has the middleware of the app's router that reports to
// Sentry, in its order, and a route for each kind of failure. Build it after
// sentrytest.Start: observability.Middleware is only there with Sentry on.
func sentryRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID(), observability.Middleware(), ErrorHandler(), Recovery(slog.New(slog.DiscardHandler)))
	r.GET("/panic", panicky)
	r.GET("/db", func(c *gin.Context) {
		response.Error(c, fmt.Errorf("list quizzes: %w", errors.New("connection refused")))
	})
	r.GET("/mapped", func(c *gin.Context) {
		response.Error(c, &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service unavailable", Err: errors.New("redis: i/o timeout")})
	})
	r.GET("/no-cause", func(c *gin.Context) {
		response.Error(c, response.New(http.StatusBadGateway, "The AI refused"))
	})
	r.GET("/ai-down", func(c *gin.Context) {
		response.Error(c, &response.AppError{Status: http.StatusServiceUnavailable, Message: "Not now", Err: fmt.Errorf("generate: %w", ai.ErrUnavailable)})
	})
	r.GET("/bad-key", func(c *gin.Context) {
		response.Error(c, &response.AppError{Status: http.StatusServiceUnavailable, Message: "Not now", Err: fmt.Errorf("generate: %w", ai.ErrBadAPIKey)})
	})
	r.GET("/bad-body", func(c *gin.Context) {
		response.Error(c, response.BadRequest("Validation failed"))
	})
	// As RequireAuth answers when Redis is down, and when a token is bad:
	// the cause in c.Errors for the log, the answer written at once.
	r.GET("/aborted-503", func(c *gin.Context) {
		err := &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service temporarily unavailable", Err: errors.New("redis: connection refused")}
		_ = c.Error(err)
		response.Abort(c, response.FromError(err))
	})
	r.GET("/aborted-401", func(c *gin.Context) {
		_ = c.Error(errors.New("token expired"))
		response.Abort(c, response.Unauthorized("Invalid or expired token"))
	})
	return r
}

func panicky(*gin.Context) { panic("a bug in a handler") }

func send(r http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// lastValue is the outermost exception of e: the error that was reported.
func lastValue(e *sentry.Event) string {
	if len(e.Exception) == 0 {
		return e.Message
	}
	return e.Exception[len(e.Exception)-1].Value
}

// A panic is reported once, by Recovery, with the stack of the panic; and
// ErrorHandler still writes the JSON 500.
func TestRecoveryReportsAPanicOnce(t *testing.T) {
	events := sentrytest.Start(t)
	rec := send(sentryRouter(), "/panic")

	var body response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusInternalServerError ||
		body.StatusCode != http.StatusInternalServerError || body.Message != "Internal server error" {
		t.Errorf("answer %d %s", rec.Code, rec.Body)
	}
	e := events.One(t)
	if e.Level != sentry.LevelFatal || e.Message != "a bug in a handler" || e.Tags["status"] != "500" || e.Tags["route"] != "/panic" {
		t.Errorf("level %q, message %q, tags %v", e.Level, e.Message, e.Tags)
	}
	found := false
	for _, th := range e.Threads {
		for _, f := range th.Stacktrace.Frames {
			found = found || strings.HasSuffix(f.Function, "panicky")
		}
	}
	if !found {
		t.Error("the event's stack has no frame of panicky, where the panic came from")
	}
}

// For a 5xx, Sentry gets the cause, not the message that the client reads;
// an AppError without a cause is reported as itself.
func TestErrorHandlerReportsTheCause(t *testing.T) {
	for path, want := range map[string]string{
		"/db":          "list quizzes: connection refused",
		"/mapped":      "redis: i/o timeout",
		"/no-cause":    "The AI refused",
		"/bad-key":     "generate: ai: the API key is not valid, or not allowed",
		"/aborted-503": "redis: connection refused",
	} {
		t.Run(path, func(t *testing.T) {
			events := sentrytest.Start(t)
			rec := send(sentryRouter(), path)
			if rec.Code < 500 {
				t.Fatalf("answer %d, want a 5xx", rec.Code)
			}
			e := events.One(t)
			if got := lastValue(e); got != want {
				t.Errorf("reported %q, want %q", got, want)
			}
			if e.Tags["status"] != fmt.Sprint(rec.Code) || e.Tags["route"] != path {
				t.Errorf("tags %v, want status %d, route %s", e.Tags, rec.Code, path)
			}
		})
	}
}

// A 4xx, and the AI's outage, are not reported, and their answers stay as
// they were: one Failure, which ErrorHandler does not write a second time
// when a middleware wrote it already.
func TestErrorHandlerSkips(t *testing.T) {
	events := sentrytest.Start(t)
	r := sentryRouter()
	for path, status := range map[string]int{"/bad-body": 400, "/aborted-401": 401, "/ai-down": 503} {
		rec := send(r, path)
		var body response.Failure
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status || body.StatusCode != status {
			t.Errorf("%s: answer %d %s (%v), want one Failure with %d", path, rec.Code, rec.Body, err, status)
		}
	}
	events.None(t)
}

// With Sentry off, every answer is as before.
func TestNoSentryNoChange(t *testing.T) {
	r := sentryRouter()
	for path, status := range map[string]int{"/panic": 500, "/db": 500, "/aborted-503": 503, "/bad-body": 400} {
		if rec := send(r, path); rec.Code != status {
			t.Errorf("%s: answer %d, want %d", path, rec.Code, status)
		}
	}
}
