package invite

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the invite endpoints on r, both behind protected:
// RequireAuth, then the per-user rate limit. Sending an invite also counts
// against inviteLimit (ratelimit.Invite, 20 an hour per user), which
// server.NewRouter builds, as it builds every limit.
//
// The workspace's id is :id, as on every route under /workspaces/:id (see
// workspace.RegisterRoutes).
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain, inviteLimit gin.HandlerFunc) {
	r.Group("/workspaces/:id", protected...).POST("/invites", inviteLimit, h.Invite)
	r.Group("/invites", protected...).POST("/accept", h.Accept)
}
