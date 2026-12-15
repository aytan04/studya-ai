// Package server builds the router and the HTTP server around it.
package server

import (
	"net/http"
	"time"
)

// NewHTTPServer wraps the router in an http.Server with timeouts,
// so slow or stuck clients cannot hold connections open forever.
func NewHTTPServer(port string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
