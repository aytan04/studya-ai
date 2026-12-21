package middleware

import (
	"net/http"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

// CORS lets the frontend at origins (config.AllowedOrigins, never empty) call
// the API from the browser, with credentials, since the browser must send the
// refresh cookie. It answers a preflight (OPTIONS) itself with 204, so nothing
// after it sees one, the rate limiter included. Other origins get 403.
func CORS(origins []string) gin.HandlerFunc {
	return cors.New(cors.Config{
		AllowOrigins:     origins,
		AllowCredentials: true,
		AllowMethods: []string{
			http.MethodGet, http.MethodPost, http.MethodPut,
			http.MethodPatch, http.MethodDelete, http.MethodOptions,
		},
		AllowHeaders: []string{"Authorization", "Content-Type", requestIDHeader},
		// The response headers the frontend may read. Content-Disposition is for
		// the PDF export (Day 13).
		ExposeHeaders: []string{
			requestIDHeader, "X-RateLimit-Limit", "X-RateLimit-Remaining",
			"Retry-After", "Content-Disposition",
		},
		MaxAge: 12 * time.Hour, // how long the browser may reuse a preflight's answer
	})
}
