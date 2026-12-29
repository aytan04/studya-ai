// Command sentrycheck checks SENTRY_DSN in .env against your Sentry project.
// It sends one test error, "studya sentry check <time>", waits until Sentry
// has answered, and says how that went:
//
//	go run ./cmd/sentrycheck
//
// It sends nothing else. The server has no route that makes a test error, on
// purpose: anyone could use it to fill your Sentry quota.
package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/joho/godotenv"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/observability"
)

// flushTimeout is how long sentrycheck waits for Sentry's answer.
const flushTimeout = 10 * time.Second

// version names the build in Sentry, as cmd/api's does: "dev" unless a build
// sets it with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func run(out io.Writer) error {
	// As in cmd/api: .env is for local development, and a variable that is
	// set already wins over it.
	_ = godotenv.Load()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.SentryDSN == "" {
		return errors.New("SENTRY_DSN is empty: put the DSN of your Sentry project in .env (Sentry: Settings, Client Keys (DSN))")
	}
	return check(out, observability.ClientOptions(cfg, observability.Release(version)), time.Now())
}

// check starts Sentry with opts, as the server does, sends the test error
// with the time now, and waits for Sentry's answer. Tests point opts.Dsn at
// a Sentry of their own.
func check(out io.Writer, opts sentry.ClientOptions, now time.Time) error {
	answers := &answerRecorder{next: http.DefaultTransport}
	opts.HTTPTransport = answers
	if err := observability.Start(opts); err != nil {
		return fmt.Errorf("%w: check SENTRY_DSN", err)
	}
	defer observability.Stop()

	message := "studya sentry check " + now.UTC().Format(time.RFC3339)
	id := sentry.CaptureException(errors.New(message))
	if id == nil {
		return errors.New("the test error was dropped before it was sent")
	}
	if !observability.Flush(flushTimeout) {
		return fmt.Errorf("no answer from Sentry within %v: check your network and SENTRY_DSN", flushTimeout)
	}
	status, err := answers.last()
	switch {
	case status == 0 && err != nil:
		return fmt.Errorf("cannot reach Sentry (%v): check your network and SENTRY_DSN", err)
	case status == 0:
		return errors.New("nothing was sent to Sentry")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("refused by Sentry (%d): SENTRY_DSN is wrong, or its key is turned off", status)
	case status < 200 || status > 299:
		return fmt.Errorf("answer %d from Sentry: check SENTRY_DSN", status)
	}
	fmt.Fprintln(out, "sent — look in your Sentry project")
	fmt.Fprintf(out, "  the error: %q (event %s)\n", message, *id)
	return nil
}

// answerRecorder is an http.RoundTripper that remembers Sentry's last
// answer: its status, or the error of a request that got none.
type answerRecorder struct {
	next   http.RoundTripper
	mu     sync.Mutex
	status int
	err    error
}

func (a *answerRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.next.RoundTrip(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.status, a.err = 0, err
		return nil, err
	}
	a.status, a.err = resp.StatusCode, nil
	return resp, nil
}

func (a *answerRecorder) last() (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status, a.err
}
