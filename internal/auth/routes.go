package auth

import "github.com/gin-gonic/gin"

// RouteLimits are the rate limits of the auth routes anyone may call.
// server.NewRouter builds them with package ratelimit, which auth cannot
// import: ratelimit imports auth for the signed-in user. A nil limit lets
// every request through, so tests can pass RouteLimits{}.
type RouteLimits struct {
	Register, Login, Google, Refresh, ForgotPassword, ResetPassword gin.HandlerFunc
}

// RegisterRoutes mounts the auth endpoints on r under /auth. protected guards
// the ones that need a signed-in user, and limits rate-limits the others.
func RegisterRoutes(r gin.IRouter, h *Handler, protected gin.HandlersChain, limits RouteLimits) {
	g := r.Group("/auth")
	// The refresh cookie is sent to these routes and no others.
	h.cookiePath = g.BasePath()

	g.POST("/register", limited(limits.Register, h.Register)...)
	g.POST("/login", limited(limits.Login, h.Login)...)
	g.POST("/google", limited(limits.Google, h.LoginWithGoogle)...)
	g.POST("/refresh", limited(limits.Refresh, h.Refresh)...)
	g.POST("/forgot-password", limited(limits.ForgotPassword, h.ForgotPassword)...)
	g.POST("/reset-password", limited(limits.ResetPassword, h.ResetPassword)...)

	signedIn := g.Group("", protected...)
	signedIn.POST("/logout", h.Logout)
	signedIn.GET("/me", h.Me)
}

// limited puts limit in front of h, if there is one.
func limited(limit, h gin.HandlerFunc) gin.HandlersChain {
	if limit == nil {
		return gin.HandlersChain{h}
	}
	return gin.HandlersChain{limit, h}
}
