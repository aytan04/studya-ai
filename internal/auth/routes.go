package auth

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the auth endpoints on r under /auth. authn guards the
// ones that need a signed-in user.
func RegisterRoutes(r gin.IRouter, h *Handler, authn *Authenticator) {
	g := r.Group("/auth")
	// The refresh cookie is sent to these routes and no others.
	h.cookiePath = g.BasePath()

	g.POST("/register", h.Register)
	g.POST("/login", h.Login)
	g.POST("/google", h.LoginWithGoogle)
	g.POST("/refresh", h.Refresh)
	g.POST("/logout", authn.RequireAuth(), h.Logout)
	g.POST("/forgot-password", h.ForgotPassword)
	g.POST("/reset-password", h.ResetPassword)
	g.GET("/me", authn.RequireAuth(), h.Me)
}
