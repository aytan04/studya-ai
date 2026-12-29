package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"

	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/server/servertest"
)

// get sends GET path to srv, with the access token token when it is not
// empty, and a query string that Sentry must never see.
func get(srv *servertest.Server, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path+"?ticket=secret-ticket", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

// wantPrivateOut fails the test if the event e kept the token, the query
// string or the IP of its request.
func wantPrivateOut(t *testing.T, e *sentry.Event, token string) {
	t.Helper()
	if e.Request == nil {
		t.Fatal("the event has no request")
	}
	if e.Request.QueryString != "" || strings.Contains(e.Request.URL, "?") || e.Request.Data != "" || e.Request.Cookies != "" {
		t.Errorf("the event's request kept private data: %+v", e.Request)
	}
	for name, value := range e.Request.Headers {
		if strings.EqualFold(name, "Authorization") || strings.Contains(value, token) {
			t.Errorf("the event kept the header %s: %s", name, value)
		}
	}
	if e.User.IPAddress != "" || e.User.Email != "" {
		t.Errorf("the event's user is %+v, want the id only", e.User)
	}
}

// Sentry through the real router. Without a database every query panics:
// the panic goes to Sentry once, with the route's pattern (never the path
// with its id), the method, the status, the request id and the user's id,
// and the client still gets the JSON 500. A 4xx goes nowhere.
func TestSentryThroughTheRouter(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	token := srv.Token(t, 42)

	rec := get(srv, "/api/v1/workspaces/7/overview", token)

	var body response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusInternalServerError ||
		body.StatusCode != http.StatusInternalServerError || body.Message != "Internal server error" {
		t.Fatalf("answer %d %s, want the JSON 500", rec.Code, rec.Body)
	}
	e := events.One(t)
	wantTags := map[string]string{
		"route":      "/api/v1/workspaces/:id/overview",
		"method":     "GET",
		"status":     "500",
		"request_id": rec.Header().Get("X-Request-ID"),
	}
	for k, v := range wantTags {
		if e.Tags[k] != v || v == "" {
			t.Errorf("tag %s = %q, want %q", k, e.Tags[k], v)
		}
	}
	if e.Level != sentry.LevelFatal || e.User.ID != "42" {
		t.Errorf("level %q, user %+v; want fatal, user 42", e.Level, e.User)
	}
	wantPrivateOut(t, e, token)

	// The client's mistakes: no token, a bad token, a route that is not there.
	for path, tok := range map[string]string{"/api/v1/workspaces/7/overview": "", "/api/v1/workspaces": "not-a-token", "/api/v1/nothing-here": token} {
		if rec := get(srv, path, tok); rec.Code >= 500 {
			t.Errorf("%s: answer %d, want a 4xx", path, rec.Code)
		}
	}
	if n := len(events.Events()); n != 1 {
		t.Errorf("%d events after the 4xx, want still 1", n)
	}
}

// With Redis down, RequireAuth answers 503 itself: Sentry gets the cause,
// the error of Redis, not the client's message. GET /health answers 503
// too, but an uptime checker asks it every minute: it goes nowhere.
func TestSentryWithRedisDown(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	token := srv.Token(t, 42)
	srv.Redis.Close()

	if rec := get(srv, "/health", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /health: answer %d, want 503", rec.Code)
	}
	events.None(t)

	rec := get(srv, "/api/v1/workspaces", token)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"message":"Service temporarily unavailable"`) {
		t.Fatalf("answer %d %s, want 503 Service temporarily unavailable", rec.Code, rec.Body)
	}
	e := events.One(t)
	if e.Tags["status"] != "503" || e.Tags["route"] != "/api/v1/workspaces" || e.Level != sentry.LevelError {
		t.Errorf("level %q, tags %v", e.Level, e.Tags)
	}
	reported := e.Exception[len(e.Exception)-1].Value
	if !strings.HasPrefix(reported, "check if token ") || !strings.Contains(reported, " is revoked: ") {
		t.Errorf("Sentry got %q, want the error of Redis", reported)
	}
	wantPrivateOut(t, e, token)
}
