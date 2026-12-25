package middleware

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// WriteDeadline gives the route it guards d, from now, to write its answer,
// in place of the server's WriteTimeout (60s, see server.NewHTTPServer). It
// is for the AI routes, which may wait for the model longer than that.
//
// WriteTimeout does not stop a handler: one that runs longer still does all
// its work (it saves its questions), but its answer cannot be written, and
// the client, who sees an error, asks again. The other routes keep 60s, so
// a slow client still cannot hold their connections for long.
func WriteDeadline(d time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		// http.ResponseController finds the connection behind gin's writer.
		// A writer that cannot take a deadline (a test's ResponseRecorder)
		// keeps the one it has: that is no error.
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(d))
		c.Next()
	}
}
