package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/server/servertest"
)

// addTestRoute adds POST /test/:id to the real router, behind the real
// RequireAuth, so that every middleware of the app runs around it. Its id
// says what the handler does: "500" fails with an error of the server,
// "404", "400" and "429" with the client's, "panic" panics; any other id
// answers 200. The server itself has no such route: a test adds it.
func addTestRoute(t *testing.T, srv *servertest.Server) {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: srv.Redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	authn := auth.NewAuthenticator(srv.Tokens, auth.NewRedisBlocklist(rdb), slog.New(slog.DiscardHandler))
	srv.Router.POST("/test/:id", authn.RequireAuth(), testHandler)
}

func testHandler(c *gin.Context) {
	switch id := c.Param("id"); id {
	case "500":
		response.Error(c, fmt.Errorf("load test %s: %w", id, errors.New("connection refused")))
	case "404":
		response.Error(c, response.NotFound("Test not found"))
	case "400":
		response.Error(c, response.BadRequest("Validation failed"))
	case "429":
		response.Error(c, response.TooManyRequests())
	case "panic":
		panic("a bug in the test handler")
	default:
		response.OK(c, response.Message{Message: "ok"})
	}
}

// The secrets that the test requests carry, which no event may hold.
const (
	testPassword = "hunter2-password"
	testTicket   = "secret-ticket"
	testCookie   = "secret-cookie"
)

// postTest sends POST /test/{id} as the user of token, with every secret a
// request may carry: the token, a cookie, a body and a query string.
func postTest(srv *servertest.Server, id, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/test/"+id+"?ticket="+testTicket, strings.NewReader(`{"password": "`+testPassword+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cookie", "refresh_token="+testCookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

// wantFailure fails the test unless rec is the JSON Failure with status.
func wantFailure(t *testing.T, rec *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	var body response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status ||
		body.Success || body.StatusCode != status || body.Message != message {
		t.Errorf("answer %d %s, want the JSON Failure %d %q", rec.Code, rec.Body, status, message)
	}
}

// wantNoSecret fails the test if the event e holds a secret of postTest's
// request anywhere, or more of the user than their id.
func wantNoSecret(t *testing.T, e *sentry.Event, token string) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, testPassword, testTicket, testCookie} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the event holds %q:\n%s", secret, b)
		}
	}
	r := e.Request
	if r == nil || r.Data != "" || r.Cookies != "" || r.QueryString != "" || strings.Contains(r.URL, "?") {
		t.Errorf("the event's request: %+v", r)
	}
	if r != nil {
		for name := range r.Headers {
			if n := strings.ToLower(name); n == "authorization" || n == "cookie" {
				t.Errorf("the event has the header %s", name)
			}
		}
	}
	if !reflect.DeepEqual(e.User, sentry.User{ID: e.User.ID}) {
		t.Errorf("the event's user is %+v, want the id only", e.User)
	}
}

// A handler that fails with an error of the server: the client gets the
// JSON 500, and Sentry ONE event, with the request's id, the route's
// pattern, the method and the status as tags, the user by id only, and the
// error's cause. Nothing secret of the request is in it.
func TestSentryGetsAnInternalError(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	addTestRoute(t, srv)
	token := srv.Token(t, 42)

	rec := postTest(srv, "500", token)

	wantFailure(t, rec, http.StatusInternalServerError, "Internal server error")
	e := events.One(t)
	want := map[string]string{"request_id": rec.Header().Get("X-Request-ID"), "route": "/test/:id", "method": "POST", "status": "500"}
	for k, v := range want {
		if e.Tags[k] != v || v == "" {
			t.Errorf("tag %s = %q, want %q", k, e.Tags[k], v)
		}
	}
	if e.Level != sentry.LevelError || e.User.ID != "42" {
		t.Errorf("level %q, user %q; want error, 42", e.Level, e.User.ID)
	}
	if got := e.Exception[len(e.Exception)-1].Value; got != "load test 500: connection refused" {
		t.Errorf("Sentry got %q, want the cause", got)
	}
	wantNoSecret(t, e, token)
}

// A 404, a 400 and a 429 are the client's mistakes: no event.
func TestSentrySkipsTheClientsMistakes(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	addTestRoute(t, srv)
	token := srv.Token(t, 42)

	wantFailure(t, postTest(srv, "404", token), http.StatusNotFound, "Test not found")
	wantFailure(t, postTest(srv, "400", token), http.StatusBadRequest, "Validation failed")
	wantFailure(t, postTest(srv, "429", token), http.StatusTooManyRequests, "Too many requests, try again later")
	events.None(t)
}

// A panic: the client still gets the JSON 500, and Sentry one event, at
// level fatal, with the stack of the panic, and nothing secret.
func TestSentryGetsAPanic(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	addTestRoute(t, srv)
	token := srv.Token(t, 42)

	rec := postTest(srv, "panic", token)

	wantFailure(t, rec, http.StatusInternalServerError, "Internal server error")
	e := events.One(t)
	if e.Level != sentry.LevelFatal || e.Message != "a bug in the test handler" || e.Tags["route"] != "/test/:id" || e.User.ID != "42" {
		t.Errorf("level %q, message %q, tags %v, user %q", e.Level, e.Message, e.Tags, e.User.ID)
	}
	found := false
	for _, th := range e.Threads {
		for _, f := range th.Stacktrace.Frames {
			found = found || strings.HasSuffix(f.Function, "testHandler")
		}
	}
	if !found {
		t.Error("the event's stack has no frame of testHandler, where the panic came from")
	}
	wantNoSecret(t, e, token)
}

// Requests at the same time, each of another user, each get an event with
// their own user and request id: one request's tags never leak into
// another's. (Without a database, GET /api/v1/workspaces panics, after
// RequireAuth has named the user.)
func TestSentryKeepsEachUserApart(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	const users = 20
	tokens := make([]string, users+1)
	for id := 1; id <= users; id++ {
		tokens[id] = srv.Token(t, int64(id))
	}

	var mu sync.Mutex
	userOfRequest := map[string]string{} // request id -> user id
	start := make(chan struct{})
	var wg sync.WaitGroup
	for id := 1; id <= users; id++ {
		wg.Go(func() {
			<-start
			req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces", nil)
			req.Header.Set("Authorization", "Bearer "+tokens[id])
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			mu.Lock()
			defer mu.Unlock()
			userOfRequest[rec.Header().Get("X-Request-ID")] = strconv.Itoa(id)
		})
	}
	close(start)
	wg.Wait()

	got := events.Events()
	if len(got) != users {
		t.Fatalf("%d events, want %d", len(got), users)
	}
	seen := map[string]bool{}
	for _, e := range got {
		want, ok := userOfRequest[e.Tags["request_id"]]
		if !ok || e.User.ID != want {
			t.Errorf("the event of request %q has the user %q, want %q", e.Tags["request_id"], e.User.ID, want)
		}
		seen[e.User.ID] = true
	}
	if len(seen) != users {
		t.Errorf("%d users in the events, want %d", len(seen), users)
	}
}

// Without SENTRY_DSN nothing changes: the same answers, and no Sentry client
// that works. (A sentry-go hub always holds a client: without one of its
// own, the SDK's no-op client, which drops everything.)
func TestSentryOffChangesNothing(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	addTestRoute(t, srv)
	token := srv.Token(t, 42)

	wantFailure(t, postTest(srv, "500", token), http.StatusInternalServerError, "Internal server error")
	wantFailure(t, postTest(srv, "panic", token), http.StatusInternalServerError, "Internal server error")
	wantFailure(t, postTest(srv, "404", token), http.StatusNotFound, "Test not found")
	if rec := postTest(srv, "ok", token); rec.Code != http.StatusOK {
		t.Errorf("a good request: %d %s", rec.Code, rec.Body)
	}
	if sentry.CurrentHub().Client().IsEnabled() {
		t.Error("a Sentry client is on without SENTRY_DSN: it could send")
	}
}
