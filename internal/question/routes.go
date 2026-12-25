package question

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

// writeDeadline is how long POST /questions has to write its answer. The
// server's WriteTimeout (60s) is shorter than generateBudget (90s): with it,
// an answer that comes late would be lost, though its questions are saved.
// It is longer than the budget and the save together, and shorter than
// lockTTL.
const writeDeadline = 120 * time.Second

// RegisterRoutes mounts the question endpoints on r under /questions, all
// behind protected: RequireAuth, then the per-user rate limit. A route with
// /:id gets a question id: its handler uses the child-row pattern (see
// workspace.CheckRole).
//
// POST also counts against the "ai-generate" limit (ratelimit.AIGenerate),
// but the service counts it itself, once the request has passed its checks:
// so no middleware for it here. It gets writeDeadline to answer.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/questions", protected...)
	g.POST("", middleware.WriteDeadline(writeDeadline), h.Generate)
	g.GET("", h.List)
	g.PATCH("/:id", h.Update)
	g.DELETE("/:id", h.Delete)
}
