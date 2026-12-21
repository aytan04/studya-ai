package settings

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the settings endpoints on r under /settings, all behind
// protected: RequireAuth, then the per-user rate limit.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/settings", protected...)
	g.GET("/profile", h.GetProfile)
	g.PATCH("/profile", h.UpdateProfile)
}
