package observability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/response"
)

// Middleware gives each request a Sentry hub of its own, a clone of the
// app's, so that the tags and the user of one request never show up in
// another's event. The hub knows the request (its URL, method and headers;
// Scrub takes out what is private) and tags each event with the request's
// request_id, route and method. It goes into the request's context, so the
// work that the request starts in the background (an email) reports with
// those tags too. With SENTRY_TRACES_SAMPLE_RATE above 0, the request is
// also measured as a transaction; a WebSocket is not, as it stays open for
// hours.
//
// It must come before Recovery: Recovery catches every panic and reports it
// itself (RequestPanic), so that ErrorHandler still writes the JSON 500.
// A request that it leaves out has no hub, and reports nothing (see
// RequestError). With Sentry off, it only calls c.Next.
//
// It is our own, not the gin integration of sentry-go: that one hands the
// request to the hub as it is, and the hub then copies the body into memory
// while the handler reads it, even though it never sends it. Our hub gets
// the request without its body.
func Middleware() gin.HandlerFunc {
	if !Enabled() {
		return func(c *gin.Context) { c.Next() }
	}
	return func(c *gin.Context) {
		hub := sentry.CurrentHub().Clone()
		// A copy of the request, without its body: given one, SetRequest
		// wraps it in a reader that copies it into a buffer.
		withoutBody := *c.Request
		withoutBody.Body = nil
		hub.Scope().SetRequest(&withoutBody)
		hub.Scope().SetTags(requestTags(c))

		ctx := sentry.SetHubOnContext(c.Request.Context(), hub)
		if tracing.Load() && !isWebSocket(c.Request) {
			tx := sentry.StartTransaction(ctx, transactionName(c),
				sentry.WithOpName("http.server"), sentry.WithTransactionSource(sentry.SourceRoute))
			defer func() {
				tx.Status = sentry.HTTPtoSpanStatus(c.Writer.Status())
				tx.Finish()
			}()
			ctx = tx.Context()
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// SetUser names the signed-in user of the request that ctx comes from, by
// their id only: each event of the request, and of the work it starts, has
// it. RequireAuth calls it once it knows the user, and so does the
// WebSocket's handshake.
func SetUser(ctx context.Context, userID int64) {
	if !Enabled() {
		return
	}
	if hub := sentry.GetHubFromContext(ctx); hub != nil {
		hub.Scope().SetUser(sentry.User{ID: strconv.FormatInt(userID, 10)})
	}
}

// RequestPanic reports rec, the value of a panic that Recovery caught in the
// request c, with the panic's stack: call it in Recovery's deferred recover,
// while that stack is still there.
func RequestPanic(c *gin.Context, rec any) {
	hub := requestHub(c)
	if hub == nil {
		return
	}
	setRequestScope(hub.Scope(), c, http.StatusInternalServerError)
	hub.RecoverWithContext(c.Request.Context(), rec)
}

// RequestError reports err, the cause of the 5xx answer status to the
// request c. It reports nothing for a status below 500, which is the
// client's mistake, nor for the AI's rate limits and outages
// (ai.ErrRateLimited, ai.ErrUnavailable, which an AI timeout is too):
// Gemini's free tier has them often, and no one here can fix them.
//
// A request without a hub of its own reports nothing, as RequestPanic does:
// the router leaves GET /health out of Middleware, as an uptime checker
// asks it every minute, and one outage would use up the Sentry quota.
//
// Sentry groups these events by their route and the type of their first
// cause. Their stacks cannot tell them apart: each one is the stack of
// ErrorHandler, which reports them all.
func RequestError(c *gin.Context, status int, err error) {
	if status < http.StatusInternalServerError || err == nil || isAINoise(err) {
		return
	}
	hub := requestHub(c)
	if hub == nil {
		return
	}
	scope := hub.Scope()
	setRequestScope(scope, c, status)
	scope.SetFingerprint([]string{c.Request.Method + " " + c.FullPath(), fmt.Sprintf("%T", rootCause(err))})
	hub.CaptureException(err)
}

// requestHub is the hub for one report of the request c: a clone of the hub
// that Middleware gave it (see hubFor). It is nil when the request has none:
// Sentry is off, or Middleware left the request out.
func requestHub(c *gin.Context) *sentry.Hub {
	if !Enabled() {
		return nil
	}
	if hub := sentry.GetHubFromContext(c.Request.Context()); hub != nil {
		return hub.Clone()
	}
	return nil
}

// requestTags are the tags of every event of the request c. The route is
// its pattern, such as /api/v1/quizzes/:id: never the path itself, which
// holds ids. A request that no route matched has no route tag.
func requestTags(c *gin.Context) map[string]string {
	tags := map[string]string{"method": c.Request.Method}
	if route := c.FullPath(); route != "" {
		tags["route"] = route
	}
	if id := c.GetString(response.RequestIDKey); id != "" {
		tags["request_id"] = id
	}
	return tags
}

// setRequestScope gives one event of the request c its tags and its status.
// Its user, when one is signed in, the request's hub has already (SetUser).
func setRequestScope(scope *sentry.Scope, c *gin.Context, status int) {
	scope.SetTags(requestTags(c))
	scope.SetTag("status", strconv.Itoa(status))
}

// transactionName names the request's transaction by its route, such as
// "GET /api/v1/quizzes/:id", so that all its requests add up as one.
func transactionName(c *gin.Context) string {
	if route := c.FullPath(); route != "" {
		return c.Request.Method + " " + route
	}
	return c.Request.Method + " (no route)"
}

// isWebSocket reports whether r asks to open a WebSocket.
func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// isAINoise reports whether err is the AI's rate limit or outage.
func isAINoise(err error) bool {
	return errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrUnavailable)
}

// rootCause is the innermost error of err's chain: the one that the others
// wrap. A join of errors is a root of its own.
func rootCause(err error) error {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return err
		}
		err = inner
	}
}
