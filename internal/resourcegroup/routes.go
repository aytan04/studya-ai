package resourcegroup

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the resource group endpoints on r under
// /resource-groups, all behind protected: RequireAuth, then the per-user rate
// limit. A route with /:id gets a group id: its handler uses the child-row
// pattern (see workspace.CheckRole).
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/resource-groups", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.PATCH("/:id", h.Rename)
	g.DELETE("/:id", h.Delete)
	g.POST("/:id/resources/:resourceId", h.AddResource)
	g.DELETE("/:id/resources/:resourceId", h.RemoveResource)
}
