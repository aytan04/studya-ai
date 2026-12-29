package contact

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts POST /contact on r. It needs no sign-in: anyone may
// write. So limit guards it by IP: ratelimit.Contact, 3 messages an hour,
// which server.NewRouter builds, as it builds every limit.
func RegisterRoutes(r gin.IRouter, h *Handler, limit gin.HandlerFunc) {
	r.POST("/contact", limit, h.Send)
}
