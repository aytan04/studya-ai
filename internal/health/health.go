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

// Status is the answer of GET /health when every check passes: "ok", and
// which build runs where. It holds nothing secret: no setting, no host.
type Status struct {
	Status  string `json:"status" example:"ok"`
	Version string `json:"version" example:"v1.2.0"` // the build's version, which `make build` sets
	Env     string `json:"env" example:"production"` // APP_ENV
}

// Handler runs every check. It answers 200 with a Status when all pass, and 503 when any fails.
// The client only sees "Service unavailable"; which check failed, and why, goes to the log.
// version and env are the build's version and APP_ENV, for the Status.
//
//	@Summary		Check that the API is up
//	@Description	Pings the database and Redis. The 200 says which version runs, and with which APP_ENV; a 503 says only that a check failed (the log says which, and why). Public, and not rate limited, for uptime checkers.
//	@Tags			health
//	@Produce		json
//	@Success		200	{object}	response.Envelope{data=Status}
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"The database or Redis does not answer"
//	@Router			/health [get]
func Handler(checks map[string]Checker, version, env string) gin.HandlerFunc {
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
		response.OK(c, Status{Status: "ok", Version: version, Env: env})
	}
}
