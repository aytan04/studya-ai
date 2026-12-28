package chat

import (
	"context"

	"github.com/aytan04/studya/internal/ws"
)

// The chat's events on the WebSocket (see package ws, and README.md).
const (
	// EventSendMessage: the user asks the AI, {chatId, content}.
	EventSendMessage = "chat:sendMessage"
	// EventEditMessage: the user changes a question and asks again,
	// {chatId, messageId, content}.
	EventEditMessage = "chat:editMessage"
)

// SocketHandlers are the chat's events on the WebSocket. Day 18 makes them
// talk to the AI; until then each answers chat:error "Not available yet".
func SocketHandlers() ws.Handlers {
	return ws.Handlers{
		EventSendMessage: notAvailableYet,
		EventEditMessage: notAvailableYet,
	}
}

// notAvailableYet answers an event that Day 18 brings.
func notAvailableYet(_ context.Context, c *ws.Client, m ws.Message) {
	c.Error(m, ws.MsgNotAvailable)
}
