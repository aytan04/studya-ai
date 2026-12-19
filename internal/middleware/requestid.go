package middleware

import (
	"crypto/rand"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

const requestIDHeader = "X-Request-ID"

// RequestID gives every request an id so its log lines can be found later.
// It keeps the id sent by a proxy or client, or makes a new one, stores it
// under response.RequestIDKey and in the request's context (see
// response.RequestIDFrom), and sends it back in X-Request-ID.
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(requestIDHeader)
		if id == "" || len(id) > 64 {
			id = rand.Text()
		}
		c.Set(response.RequestIDKey, id)
		c.Request = c.Request.WithContext(response.WithRequestID(c.Request.Context(), id))
		c.Header(requestIDHeader, id)
		c.Next()
	}
}
