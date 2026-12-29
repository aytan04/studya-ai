// Package sentrytest turns Sentry on for a test, with a Transport that keeps
// the events instead of sending them, so the test can read what Sentry would
// get. Only tests import it.
//
//	events := sentrytest.Start(t) // before the router: see Start
//	... a request that panics ...
//	e := events.One(t)
package sentrytest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/observability"
)

// Transport is a sentry.Transport that keeps each event as Sentry would get
// it: after observability.Scrub.
type Transport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

var _ sentry.Transport = (*Transport)(nil)

func (t *Transport) Configure(sentry.ClientOptions)        {}
func (t *Transport) Flush(time.Duration) bool              { return true }
func (t *Transport) FlushWithContext(context.Context) bool { return true }
func (t *Transport) Close()                                {}

// SendEvent keeps e.
func (t *Transport) SendEvent(e *sentry.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, e)
}

// Events returns the events sent so far, the oldest first.
func (t *Transport) Events() []*sentry.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*sentry.Event(nil), t.events...)
}

// One returns the only event sent so far, and stops the test when there is
// none, or more than one.
func (t *Transport) One(tb testing.TB) *sentry.Event {
	tb.Helper()
	events := t.Events()
	if len(events) != 1 {
		tb.Fatalf("sentrytest: %d events sent, want 1: %s", len(events), describe(events))
	}
	return events[0]
}

// None stops the test when any event was sent.
func (t *Transport) None(tb testing.TB) {
	tb.Helper()
	if events := t.Events(); len(events) > 0 {
		tb.Fatalf("sentrytest: %d events sent, want none: %s", len(events), describe(events))
	}
}

// Start turns Sentry on as observability.Init does with a DSN, the same
// options and Scrub included, but with a Transport that keeps the events, and
// returns that Transport. Sentry is off again when the test ends. Call it
// before the router is built: the router puts observability.Middleware in
// only when Sentry is on.
func Start(tb testing.TB) *Transport {
	tb.Helper()
	tr := &Transport{}
	// The DSN is never used: the Transport sends nothing anywhere.
	opts := observability.ClientOptions(&config.Config{AppEnv: "test", SentryDSN: "https://public@sentry.invalid/1"}, "studya@test")
	opts.Transport = tr
	if err := observability.Start(opts); err != nil {
		tb.Fatalf("sentrytest: %v", err)
	}
	tb.Cleanup(observability.Stop)
	return tr
}

// describe sums up events for a failed check: the level, the message or the
// first exception, and the tags of each.
func describe(events []*sentry.Event) string {
	var s string
	for _, e := range events {
		what := e.Message
		if len(e.Exception) > 0 {
			what = e.Exception[len(e.Exception)-1].Value
		}
		s += "\n  " + string(e.Level) + " " + what + " " + tagsOf(e)
	}
	return s
}

func tagsOf(e *sentry.Event) string {
	s := "{"
	for k, v := range e.Tags {
		s += " " + k + "=" + v
	}
	return s + " }"
}
