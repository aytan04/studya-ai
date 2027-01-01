package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The check asks GET /health on this machine: at PORT, or at the API's
// default port 3000 when PORT is not set.
func TestHealthURL(t *testing.T) {
	for _, c := range []struct{ port, want string }{
		{"", "http://127.0.0.1:3000/health"},
		{"8080", "http://127.0.0.1:8080/health"},
	} {
		if got := healthURL(c.port); got != c.want {
			t.Errorf("healthURL(%q) = %q, want %q", c.port, got, c.want)
		}
	}
}

// The check waits 3 seconds, as the Dockerfile and docker-compose.yml expect.
func TestTimeout(t *testing.T) {
	if timeout != 3*time.Second {
		t.Errorf("timeout = %v, want 3s", timeout)
	}
}

// A 200 from GET /health is healthy: exit code 0, and nothing on stderr.
func TestCheckHealthy(t *testing.T) {
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	var stderr bytes.Buffer
	if code := check(srv.URL+"/health", time.Second, &stderr); code != 0 || stderr.Len() > 0 {
		t.Errorf("exit code %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	if method != http.MethodGet || path != "/health" {
		t.Errorf("the check sent %s %s, want GET /health", method, path)
	}
}

// Any other answer, no answer, and a slow answer are unhealthy: exit code 1,
// and the reason on stderr.
func TestCheckUnhealthy(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable) // the database or Redis does not answer
	}))
	defer down.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // answers only when the client gives up
	}))
	defer func() {
		slow.CloseClientConnections() // so that Close does not wait for a check that never gave up
		slow.Close()
	}()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close() // nothing listens there any more

	for _, c := range []struct{ name, url, want string }{
		{"503", down.URL + "/health", "healthcheck: GET /health answered 503 Service Unavailable"},
		{"nothing listens", gone.URL + "/health", "healthcheck: "},
		{"too slow", slow.URL + "/health", "Client.Timeout exceeded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stderr bytes.Buffer
			done := make(chan int, 1)
			go func() { done <- check(c.url, 200*time.Millisecond, &stderr) }()
			select {
			case code := <-done:
				if code != 1 || !strings.Contains(stderr.String(), c.want) {
					t.Errorf("exit code %d, stderr %q; want 1 and %q", code, stderr.String(), c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the check did not give up after its timeout of 200ms")
			}
		})
	}
}
