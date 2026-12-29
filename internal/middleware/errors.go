// Package middleware holds the gin middleware every request goes through.
package middleware

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// ErrorHandler turns the error a handler passed to response.Error into a Failure body.
// Unknown errors become 500 and their cause is only logged, never sent to the client.
// The cause of a 5xx also goes to Sentry (observability.RequestError): the
// server is at fault. A 4xx does not: the client is.
func ErrorHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		if len(c.Errors) == 0 {
			return // nothing went wrong
		}
		err := c.Errors.Last().Err
		appErr := response.FromError(err)
		status := appErr.Status
		if c.Writer.Written() {
			// The answer is out already: a middleware wrote it with
			// response.Abort, and left the cause here for the log, as
			// RequireAuth does when Redis is down. A 5xx still goes to Sentry.
			status = c.Writer.Status()
		}
		// A panic Recovery has reported already, with its stack.
		var p recoveredPanic
		if status >= http.StatusInternalServerError && !errors.As(err, &p) {
			observability.RequestError(c, status, causeOf(appErr))
		}
		if !c.Writer.Written() {
			response.Abort(c, appErr)
		}
	}
}

// causeOf is the error of e that Sentry gets: the real cause, not the
// message that the client reads. An AppError without a cause is its own.
func causeOf(e *response.AppError) error {
	if e.Err != nil {
		return e.Err
	}
	return e
}
