package middleware

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// DefaultBodyLimit is the most of a request body a handler may read: plenty
// for any JSON the API takes.
const DefaultBodyLimit int64 = 1 << 20 // 1 MB

// originalBodyKey is where BodyLimit keeps the body it wrapped, for a later
// BodyLimit to wrap instead.
type originalBodyKey struct{}

// BodyLimit lets a handler read at most maxBytes of the request body: past
// that, reading fails with *http.MaxBytesError, which response.FromError turns
// into 413.
//
// The router puts it on every request with DefaultBodyLimit, multipart ones
// too: ShouldBindJSON reads a body whatever its Content-Type, so skipping them
// would let any client past the limit of every JSON route. A route that takes
// more (the uploads, Day 10) puts its own BodyLimit on, which replaces the
// router's: wrapped inside it, a bigger limit could never apply.
func BodyLimit(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		body := c.Request.Body
		if v, ok := c.Get(originalBodyKey{}); ok {
			body = v.(io.ReadCloser)
		} else {
			c.Set(originalBodyKey{}, body)
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, body, maxBytes)
		c.Next()
	}
}
