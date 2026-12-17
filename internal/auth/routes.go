package auth

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the auth endpoints on r under /auth.
func RegisterRoutes(r gin.IRouter, h *Handler) {
	g := r.Group("/auth")
	// The refresh cookie is sent to these routes and no others.
	h.cookiePath = g.BasePath()

	g.POST("/register", h.Register)
	g.POST("/login", h.Login)
	g.POST("/refresh", h.Refresh)
	g.POST("/logout", h.Logout)
	g.GET("/me", RequireAuth(h.svc.tokens), h.Me)
}
