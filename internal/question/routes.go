package question

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

// writeDeadline is how long POST /questions and POST
// /questions/:id/regenerate have to write their answer. The server's
// WriteTimeout (60s) is shorter than generateBudget (90s): with it, an
// answer that comes late would be lost, though its questions are saved. It
// is longer than the budget and the save together.
const writeDeadline = 120 * time.Second

// RegisterRoutes mounts the question endpoints on r under /questions, all
// behind protected: RequireAuth, then the per-user rate limit. A route with
// /:id gets a question id: its handler uses the child-row pattern (see
// workspace.CheckRole).
//
// POST also counts against the "ai-generate" limit (ratelimit.AIGenerate),
// regenerate against "ai-regenerate" and the PDF export against "export",
// but the service counts them itself, once the request has passed its
// checks: so no middleware for them here. The two AI routes get
// writeDeadline to answer.
//
// GET /export/pdf and the /:id routes never clash: a request for
// /questions/export/pdf with another method finds no route of that path, and
// a later GET /:id would still leave /export/pdf to its own handler (Gin
// tries the fixed path first). router_test.go checks it.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/questions", protected...)
	g.POST("", middleware.WriteDeadline(writeDeadline), h.Generate)
	g.GET("", h.List)
	g.GET("/export/pdf", h.ExportPDF)
	g.PATCH("/:id", h.Update)
	g.DELETE("/:id", h.Delete)
	g.POST("/:id/regenerate", middleware.WriteDeadline(writeDeadline), h.Regenerate)
}
