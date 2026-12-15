// Package health answers GET /health with whether the API's dependencies are up.
package health

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// Checker reports whether one dependency (database, cache, ...) answers.
type Checker func(ctx context.Context) error

const checkTimeout = 2 * time.Second

// Handler runs every check. It answers 200 when all pass and 503 when any fails.
// The client only sees "Service unavailable"; which check failed, and why, goes to the log.
func Handler(checks map[string]Checker) gin.HandlerFunc {
	return func(c *gin.Context) {
		var errs []error
		for name, check := range checks {
			ctx, cancel := context.WithTimeout(c.Request.Context(), checkTimeout)
			if err := check(ctx); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
			cancel()
		}

		if len(errs) > 0 {
			response.Error(c, &response.AppError{
				Status:  http.StatusServiceUnavailable,
				Message: "Service unavailable",
				Err:     errors.Join(errs...),
			})
			return
		}
		response.OK(c, gin.H{"status": "ok"})
	}
}
