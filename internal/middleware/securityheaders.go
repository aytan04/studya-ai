package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// SecurityHeaders tells the browser to be strict with every response: no
// guessing the content type, no framing, no referrer, nothing loaded or run.
func SecurityHeaders(production bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		// The API sends JSON, which needs nothing from a page. Swagger UI (Day 19,
		// under /swagger) is a page with scripts and styles, so it gets no CSP.
		if !strings.HasPrefix(c.Request.URL.Path, "/swagger") {
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		}
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-site")
		h.Set("X-Permitted-Cross-Domain-Policies", "none")
		// HSTS makes the browser use https for this host, on every port, for a
		// year. Only production always answers over https: on localhost it would
		// break every plain-http dev server.
		if production {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}
