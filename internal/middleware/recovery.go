package middleware

import (
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// Recovery stops a panic in a handler from crashing the server.
// It logs the stack, reports the panic to Sentry with that stack, and hands
// the panic to ErrorHandler, which answers 500.
func Recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.ErrorContext(c.Request.Context(), "panic recovered",
					"panic", rec,
					"request_id", c.GetString(response.RequestIDKey),
					"stack", string(debug.Stack()),
				)
				// Here, in the deferred call, the stack still holds the panic.
				observability.RequestPanic(c, rec)
				response.Error(c, recoveredPanic{value: rec})
			}
		}()
		c.Next()
	}
}

// recoveredPanic is the error that Recovery hands to ErrorHandler for a
// panic. Recovery has reported it to Sentry already, so ErrorHandler does
// not report it again.
type recoveredPanic struct{ value any }

func (p recoveredPanic) Error() string { return fmt.Sprintf("panic: %v", p.value) }
