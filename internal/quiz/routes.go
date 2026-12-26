package quiz

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the quiz endpoints on r under /quizzes, all behind
// protected: RequireAuth, then the per-user rate limit. A route with /:id
// gets a quiz id: its handler uses the child-row pattern (see
// workspace.CheckRole).
//
// POST /:id/attempts also counts against the "quiz-attempt" limit
// (ratelimit.QuizAttempt), but the service counts it itself, once it has
// found the quiz: so no middleware for it here.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/quizzes", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.GET("/:id", h.Get)
	g.DELETE("/:id", h.Delete)
	g.POST("/:id/attempts", h.Submit)
	g.GET("/:id/attempts", h.ListAttempts)
	g.GET("/:id/attempts/:attemptId", h.GetAttempt)
}
