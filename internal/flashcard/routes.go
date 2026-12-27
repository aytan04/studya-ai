package flashcard

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

// writeDeadline is how long POST /flashcards/sets has to write its answer.
// The server's WriteTimeout (60s) is shorter than generateBudget (90s): with
// it, an answer that comes late would be lost, though its set is saved. It
// is longer than the budget and the save together.
const writeDeadline = 120 * time.Second

// RegisterRoutes mounts the flashcard endpoints on r under /flashcards, all
// behind protected: RequireAuth, then the per-user rate limit. A route with
// /sets/:id gets a set id, one with /cards/:id a card id: their handlers use
// the child-row pattern (see workspace.CheckRole).
//
// POST /sets also counts against the "ai-generate" limit
// (ratelimit.AIGenerate), which question generation shares, but the service
// counts it itself, once the request has passed its checks: so no
// middleware for it here. It gets writeDeadline to answer.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/flashcards", protected...)
	g.POST("/sets", middleware.WriteDeadline(writeDeadline), h.Generate)
	g.GET("/sets", h.List)
	g.GET("/sets/:id", h.Get)
	g.PATCH("/sets/:id", h.UpdateSet)
	g.DELETE("/sets/:id", h.DeleteSet)
	g.POST("/sets/:id/cards", h.AddCard)
	g.PATCH("/cards/:id", h.UpdateCard)
	g.DELETE("/cards/:id", h.DeleteCard)
}
