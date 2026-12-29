// Package observability reports the server's errors to Sentry, when
// SENTRY_DSN is set:
//
//   - a panic in a request, with its stack (Recovery calls RequestPanic);
//   - the cause of a 5xx answer (ErrorHandler calls RequestError), but not
//     the AI's rate limits and outages, which Gemini's free tier often has;
//   - a panic in background work, tagged with its component (Panic);
//   - an email that could not be sent, as a warning (MailFailure);
//   - AI settings that Gemini refuses, met in background work (Misconfigured).
//
// A 4xx is never reported: it is the client's mistake, and would only use up
// the quota. Before an event leaves, Scrub takes out what must stay private.
// Without SENTRY_DSN, Sentry is off: every function here does nothing, and
// the app runs as before.
package observability

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/aytan04/studya/internal/config"
)

var (
	// enabled is whether Sentry is on: Init found a DSN, or a test called
	// Start.
	enabled atomic.Bool
	// tracing is whether requests are measured as transactions:
	// SENTRY_TRACES_SAMPLE_RATE is above 0.
	tracing atomic.Bool
)

// Init starts Sentry when cfg.SentryDSN is set, and does nothing without it.
// release names this build in Sentry (see Release). It fails on a DSN that
// Sentry cannot read, so a typo stops the server at startup.
func Init(cfg *config.Config, release string) error {
	if cfg.SentryDSN == "" {
		return nil
	}
	return Start(ClientOptions(cfg, release))
}

// ClientOptions are the settings that Init starts Sentry with. cmd/sentrycheck
// and the tests start it with them too, so that each event is scrubbed the
// same way.
func ClientOptions(cfg *config.Config, release string) sentry.ClientOptions {
	return sentry.ClientOptions{
		Dsn:         cfg.SentryDSN,
		Environment: cfg.AppEnv,
		Release:     release,
		// No user data is collected: no user info (IP), no request body, no
		// cookies, no query string. This is what SendDefaultPII: false did,
		// which sentry-go v0.50 deprecates for DataCollection. Scrub checks
		// each event all the same.
		DataCollection: &sentry.DataCollection{
			UserInfo:    sentry.Set(false),
			HTTPBodies:  []sentry.BodyType{},
			Cookies:     &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff},
			QueryParams: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff},
		},
		// A message gets the stack of where it was captured, as an error does.
		AttachStacktrace: true,
		// Sentry keeps no transaction at all without EnableTracing.
		EnableTracing:         cfg.SentryTracesSampleRate > 0,
		TracesSampleRate:      cfg.SentryTracesSampleRate,
		BeforeSend:            Scrub,
		BeforeSendTransaction: Scrub,
	}
}

// Start starts Sentry with opts and turns this package on. Init calls it;
// a test calls it with a Transport of its own, and Stop at its end.
func Start(opts sentry.ClientOptions) error {
	if err := sentry.Init(opts); err != nil {
		return fmt.Errorf("start sentry: %w", err)
	}
	tracing.Store(opts.EnableTracing)
	enabled.Store(true)
	return nil
}

// Stop turns Sentry off again: nothing is reported after it. It is for the
// tests that called Start; the server never stops Sentry, it only flushes it.
// The hub then holds the SDK's no-op client, which drops everything (a hub
// always has a client), and whose Close does nothing.
func Stop() {
	enabled.Store(false)
	tracing.Store(false)
	hub := sentry.CurrentHub()
	hub.Client().Close()
	hub.BindClient(nil)
}

// Enabled reports whether Sentry is on.
func Enabled() bool {
	return enabled.Load()
}

// Flush waits up to timeout for the events still on their way to Sentry, and
// reports whether all of them got there. main calls it last, when the server
// stops. With Sentry off it returns true at once.
func Flush(timeout time.Duration) bool {
	if !Enabled() {
		return true
	}
	return sentry.Flush(timeout)
}

// Release names a build in Sentry, so an error shows which code it came
// from: "studya@" and the build's version (see cmd/api's version), such as
// studya@v1.2.0, studya@dc9e55b, or studya@dev for a build without one.
func Release(version string) string {
	return "studya@" + version
}
