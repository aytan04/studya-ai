package workbench

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the workbench endpoints on r under /workbenches, all
// behind protected: RequireAuth, then the per-user rate limit. A route with
// /:id gets a workbench id: its handler uses the child-row pattern (see
// workspace.CheckRole).
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/workbenches", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.PATCH("/:id", h.Rename)
	g.DELETE("/:id", h.Delete)
	g.GET("/:id/resources", h.ListResources)
	g.PUT("/:id/resources", h.SetResources)
}
