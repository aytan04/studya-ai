package ws

import (
	"slices"

	"github.com/gin-gonic/gin"
)

// RegisterRoutes mounts the socket's two routes:
//
//   - POST /chat/ws-ticket on api, behind protected (RequireAuth, then the
//     per-user limit) and then ticketLimit ("ws-ticket");
//   - GET /chat on root, outside /api/v1: the WebSocket, behind
//     connectLimit ("ws-connect", by IP) only. It needs no RequireAuth: it
//     checks its caller itself, after the upgrade, by the ticket or the
//     Authorization header.
func RegisterRoutes(root, api gin.IRouter, h *Handler, protected gin.HandlersChain, ticketLimit, connectLimit gin.HandlerFunc) {
	api.POST("/chat/ws-ticket", append(slices.Clone(protected), ticketLimit, h.Ticket)...)
	root.GET("/chat", connectLimit, h.Connect)
}
