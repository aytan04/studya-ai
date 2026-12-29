package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/observability"
)

// testTime is the time in the test error.
var testTime = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

// fakeSentry is a Sentry that answers every request with status, and keeps
// the bodies it got.
type fakeSentry struct {
	mu     sync.Mutex
	paths  []string
	bodies []string
}

func newFakeSentry(t *testing.T, status int) (*fakeSentry, string) {
	t.Helper()
	f := &fakeSentry{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Errorf("a gzip body that is not gzip: %v", err)
				return
			}
			body = zr
		}
		b, _ := io.ReadAll(body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.bodies = append(f.bodies, string(b))
		f.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	// A DSN names the project's key and number; the server's address is its host.
	return f, "http://public@" + strings.TrimPrefix(srv.URL, "http://") + "/1"
}

// options are the server's Sentry options, with the DSN dsn.
func options(dsn string) config.Config {
	return config.Config{AppEnv: "test", SentryDSN: dsn}
}

func TestCheck(t *testing.T) {
	sentry, dsn := newFakeSentry(t, http.StatusOK)
	cfg := options(dsn)
	var out bytes.Buffer

	if err := check(&out, observability.ClientOptions(&cfg, "studya@test"), testTime); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}
	if !strings.HasPrefix(out.String(), "sent — look in your Sentry project\n") {
		t.Errorf("check wrote %q", out.String())
	}
	sentry.mu.Lock()
	defer sentry.mu.Unlock()
	if len(sentry.bodies) != 1 || sentry.paths[0] != "/api/1/envelope/" {
		t.Fatalf("Sentry got %d requests (%v), want 1 to /api/1/envelope/", len(sentry.bodies), sentry.paths)
	}
	if !strings.Contains(sentry.bodies[0], "studya sentry check 2026-12-29T10:00:00Z") {
		t.Errorf("the event lacks the test error:\n%s", sentry.bodies[0])
	}
	if observability.Enabled() {
		t.Error("check left Sentry on")
	}
}

// A Sentry that refuses the key, or answers anything but 2xx, makes check
// fail with a hint at SENTRY_DSN.
func TestCheckRefused(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusUnauthorized: "refused by Sentry (401): SENTRY_DSN is wrong",
		http.StatusForbidden:    "refused by Sentry (403)",
		http.StatusNotFound:     "answer 404 from Sentry: check SENTRY_DSN",
	} {
		_, dsn := newFakeSentry(t, status)
		cfg := options(dsn)
		var out bytes.Buffer
		err := check(&out, observability.ClientOptions(&cfg, "studya@test"), testTime)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d: check = %v, want %q", status, err, want)
		}
		if out.Len() != 0 {
			t.Errorf("status %d: check wrote %q, want nothing", status, out.String())
		}
	}
}

// A Sentry that cannot be reached makes check say so.
func TestCheckUnreachable(t *testing.T) {
	// A port that was free a moment ago: nothing answers there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	cfg := options("http://public@" + addr + "/1")

	err = check(io.Discard, observability.ClientOptions(&cfg, "studya@test"), testTime)
	if err == nil || !strings.Contains(err.Error(), "cannot reach Sentry") {
		t.Errorf("check = %v, want cannot reach Sentry", err)
	}
}

// A DSN that Sentry cannot read fails at once.
func TestCheckBadDSN(t *testing.T) {
	cfg := options("not a dsn")
	err := check(io.Discard, observability.ClientOptions(&cfg, "studya@test"), testTime)
	if err == nil || !strings.Contains(err.Error(), "check SENTRY_DSN") {
		t.Errorf("check = %v, want an error about SENTRY_DSN", err)
	}
	if observability.Enabled() {
		t.Error("Sentry is on after a DSN it cannot read")
	}
}

// Without SENTRY_DSN, run says where to put it, and sends nothing.
func TestRunWithoutDSN(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://localhost:5432/study")
	t.Setenv("REDIS_URL", "redis://localhost:6379/0")
	t.Setenv("JWT_ACCESS_SECRET", strings.Repeat("a", 32))
	t.Setenv("JWT_REFRESH_SECRET", strings.Repeat("b", 32))
	t.Setenv("SENTRY_DSN", "")
	err := run(io.Discard)
	if err == nil || !strings.Contains(err.Error(), "SENTRY_DSN is empty") {
		t.Errorf("run = %v, want SENTRY_DSN is empty", err)
	}
}
