package chat

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the chat endpoints on r under /chat, all behind
// protected: RequireAuth, then the per-user rate limit. A route with /:id
// gets a chat id: its handler uses the child-row pattern (see
// workspace.CheckRole), whose query finds only the caller's own chats.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain) {
	g := r.Group("/chat", protected...)
	g.POST("", h.Create)
	g.GET("", h.List)
	g.GET("/:id", h.Get)
	g.DELETE("/:id", h.Delete)
}
