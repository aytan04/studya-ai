// Package middleware holds the gin middleware every request goes through.
package middleware

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// ErrorHandler turns the error a handler passed to response.Error into a Failure body.
// Unknown errors become 500 and their cause is only logged, never sent to the client.
func ErrorHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		// Nothing to do, or the handler already wrote its own response.
		if len(c.Errors) == 0 || c.Writer.Written() {
			return
		}
		response.Abort(c, response.FromError(c.Errors.Last().Err))
	}
}
