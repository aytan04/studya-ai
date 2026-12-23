package workspace

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the workspace endpoints on r under /workspaces, all
// behind protected: RequireAuth, then the per-user rate limit.
//
// Every route under /workspaces/:id names its parameter :id, the member routes
// below and the invite routes to come included: gin's router allows one name
// per path segment, and panics at startup on a second one.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/workspaces", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.GET("/:id/overview", h.Overview)
	g.PATCH("/:id", h.Update)
	g.DELETE("/:id", h.Delete)
}

// RegisterMemberRoutes mounts the member endpoints on r under
// /workspaces/:id/members, behind protected like RegisterRoutes.
//
// DELETE …/members/me and DELETE …/members/:memberId share their last segment.
// gin (1.12 in go.mod) allows this: it tries the fixed word "me" before the
// parameter. So DELETE …/members/me reaches Leave, and any other word reaches
// Remove as :memberId, which refuses one that is not a number.
// TestDeleteMembersMeIsLeave proves it.
func RegisterMemberRoutes(r gin.IRouter, h *MemberHandler, protected gin.HandlersChain) {
	g := r.Group("/workspaces/:id", protected...)
	g.GET("/members", h.List)
	g.PATCH("/members/:memberId", h.ChangeRole)
	g.DELETE("/members/:memberId", h.Remove)
	g.DELETE("/members/me", h.Leave)
}
