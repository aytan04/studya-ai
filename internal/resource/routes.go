package resource

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

// formOverhead is the room an upload's body has past the file itself, for the
// multipart form around it: its boundaries and part headers.
const formOverhead = 1 << 20 // 1 MB

// RegisterRoutes mounts the resource endpoints on r under /resources, all
// behind protected: RequireAuth, then the per-user rate limit. The route with
// /:id gets a resource id: its handler uses the child-row pattern (see
// workspace.CheckRole).
//
// An upload also counts against uploadLimit (ratelimit.Upload, 30 an hour per
// user), which server.NewRouter builds, as it builds every limit. Its body
// may be as big as the largest file plus formOverhead: its own BodyLimit
// replaces the router's 1 MB.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain, uploadLimit gin.HandlerFunc) {
	g := r.Group("/resources", protected...)
	g.POST("/upload", uploadLimit, middleware.BodyLimit(h.svc.maxBytes+formOverhead), h.Upload)
	g.GET("", h.List)
	// While a file's extractionStatus is pending or processing, the frontend
	// polls this route: 2–3 seconds between polls is enough, as most files
	// are done in a few seconds. It counts against the rate limits like any
	// other request.
	g.GET("/:id/content", h.Content)
	g.DELETE("/:id", h.Delete)
}
