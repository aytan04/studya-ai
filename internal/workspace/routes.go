package workspace

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the workspace endpoints on r under /workspaces, all
// behind protected: RequireAuth, then the per-user rate limit.
//
// Every route under /workspaces/:id names its parameter :id, and the ones to
// come must too, members and invites (day 8) included: gin's router allows one
// name per path segment, and panics at startup on a second one.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/workspaces", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.GET("/:id/overview", h.Overview)
	g.PATCH("/:id", h.Update)
	g.DELETE("/:id", h.Delete)
}
