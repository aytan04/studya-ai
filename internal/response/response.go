// Package response writes every reply in the same shape,
// like Nextudy's TransformInterceptor and HttpExceptionFilter:
//
//	success: { "success": true,  "data": ... }
//	error:   { "success": false, "statusCode": 404, "message": "...", ... }
package response

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// RequestIDKey is where the request-id middleware stores the id in gin.Context.
const RequestIDKey = "request_id"

// requestIDContextKey is where the request-id middleware also stores the id in
// the request's context.Context, for code that gets no gin.Context, like a service.
type requestIDContextKey struct{}

// WithRequestID returns a copy of ctx that carries the request id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, id)
}

// RequestIDFrom returns the request id ctx carries, or "" if it carries none.
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDContextKey{}).(string)
	return id
}

type Envelope struct {
	Success bool `json:"success"`
	Data    any  `json:"data"`
}

type Failure struct {
	Success    bool         `json:"success"`
	StatusCode int          `json:"statusCode"`
	Message    string       `json:"message"`
	Errors     []FieldError `json:"errors,omitempty"`
	Path       string       `json:"path"`
	RequestID  string       `json:"requestId,omitempty"`
	Timestamp  time.Time    `json:"timestamp"`
}

// OK sends 200 with data.
func OK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, Envelope{Success: true, Data: data})
}

// Created sends 201 with data.
func Created(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, Envelope{Success: true, Data: data})
}

// Error hands err to the error middleware, which turns it into a Failure.
// Call it in a handler and then return.
func Error(c *gin.Context, err error) {
	_ = c.Error(err)
	c.Abort()
}

// Abort writes an AppError as a Failure body right now, with a Retry-After
// header when the AppError has a RetryAfter.
func Abort(c *gin.Context, e *AppError) {
	if e.RetryAfter > 0 {
		// Whole seconds, rounded up, so a client that waits that long gets in.
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(e.RetryAfter.Seconds()))))
	}
	c.AbortWithStatusJSON(e.Status, Failure{
		Success:    false,
		StatusCode: e.Status,
		Message:    e.Message,
		Errors:     e.Fields,
		Path:       c.Request.URL.Path,
		RequestID:  c.GetString(RequestIDKey),
		Timestamp:  time.Now().UTC(),
	})
}
