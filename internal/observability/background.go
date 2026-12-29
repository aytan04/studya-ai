package observability

import (
	"context"
	"errors"

	"github.com/getsentry/sentry-go"

	"github.com/aytan04/studya/internal/ai"
)

// The components of the background work, as their events are tagged.
const (
	ComponentProcessor = "processor" // the work on uploaded files
	ComponentEmail     = "email"     // the emails that requests start
	ComponentChat      = "chat"      // the chat's messages and AI answers
	ComponentWebSocket = "websocket" // the hub's work for the sockets
)

// Panic reports rec, the value of a panic that background work caught, with
// the panic's stack: call it in that work's deferred recover. component says
// which work (ComponentProcessor, …). The work of a request, such as its
// email, reports with that request's tags.
func Panic(ctx context.Context, component string, rec any) {
	hub := hubFor(ctx)
	if hub == nil {
		return
	}
	hub.Scope().SetTag("component", component)
	hub.RecoverWithContext(ctx, rec)
}

// MailFailure reports err, the reason why an email could not be sent, as a
// warning: someone did not get their email. email names it as the log does,
// such as "send the invite email".
func MailFailure(ctx context.Context, email string, err error) {
	hub := hubFor(ctx)
	if hub == nil || err == nil {
		return
	}
	scope := hub.Scope()
	scope.SetTag("component", ComponentEmail)
	scope.SetTag("email", email)
	scope.SetLevel(sentry.LevelWarning)
	hub.CaptureException(err)
}

// Misconfigured reports err when it means that the server's AI settings are
// wrong: Gemini refuses the API key (ai.ErrBadAPIKey) or the model
// (ai.ErrBadModel). component says which background work met it
// (ComponentProcessor, ComponentChat): no request answers there, so
// ErrorHandler cannot report it. Any other error it leaves alone; the caller
// logs it.
func Misconfigured(ctx context.Context, component string, err error) {
	if !errors.Is(err, ai.ErrBadAPIKey) && !errors.Is(err, ai.ErrBadModel) {
		return
	}
	hub := hubFor(ctx)
	if hub == nil {
		return
	}
	hub.Scope().SetTag("component", component)
	hub.CaptureException(err)
}

// hubFor is the hub for one report: a clone of the hub of the request that
// ctx comes from (see Middleware), with that request's tags and user, or,
// for work that no request started, a clone of the app's. Each report gets
// a clone of its own, so it can set its tags without a lock: a sentry-go
// hub is not safe for goroutines that share it, and the work of one request
// (its emails, its socket's messages) runs in several. It is nil when
// Sentry is off.
func hubFor(ctx context.Context) *sentry.Hub {
	if !Enabled() {
		return nil
	}
	if hub := sentry.GetHubFromContext(ctx); hub != nil {
		return hub.Clone()
	}
	return sentry.CurrentHub().Clone()
}
