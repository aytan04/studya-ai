package middleware

import (
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// Recovery stops a panic in a handler from crashing the server.
// It logs the stack and hands the panic to ErrorHandler, which answers 500.
func Recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.ErrorContext(c.Request.Context(), "panic recovered",
					"panic", rec,
					"request_id", c.GetString(response.RequestIDKey),
					"stack", string(debug.Stack()),
				)
				response.Error(c, fmt.Errorf("panic: %v", rec))
			}
		}()
		c.Next()
	}
}
