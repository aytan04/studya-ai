package chat

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the chat endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Create handles POST /chat.
//
//	@Summary		Create a chat
//	@Description	Makes a chat of the signed-in user in the workbench, without messages. Any member of its workspace may chat. A chat is private: only its own user may list, read or delete it, not even the workspace's owner. The title is trimmed of spaces; left out or empty, it is "New chat". A user may have at most 100 chats in one workbench.
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateRequest	true	"The workbench, and the title (optional)"
//	@Success		201		{object}	response.Envelope{data=ChatResponse}
//	@Failure		400		{object}	response.Failure	"The workbenchId is missing or not a positive integer, the title is over 200 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404		{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		409		{object}	response.Failure	"The user has 100 chats in this workbench already"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/chat [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	chat, err := h.svc.Create(c.Request.Context(), auth.MustCurrentUser(c).UserID, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, chat)
}

// List handles GET /chat?workbenchId=.
//
//	@Summary		List my chats in a workbench
//	@Description	The signed-in user's own chats in the workbench, most recently updated first, each with how many messages it has and when its newest one came (null while it has none). Never anyone else's chats: those are private. Any member of the workbench's workspace may list theirs. No chats give an empty list.
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workbenchId	query		int	true	"Workbench id"
//	@Success		200			{object}	response.Envelope{data=[]ChatResponse}
//	@Failure		400			{object}	response.Failure	"The workbenchId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/chat [get]
func (h *Handler) List(c *gin.Context) {
	var q ListQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.List(c.Request.Context(), auth.MustCurrentUser(c).UserID, q.WorkbenchID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// Get handles GET /chat/:id.
//
//	@Summary		Get one of my chats with its messages
//	@Description	The chat and a page of its messages, oldest first: the newest limit (50 by default, at most 100) of the messages older than before (of all of them when before is left out). hasMore is true when older messages are left: ask for them with before = the id of the first message of this page. Only the chat's own user may read it: for anyone else, the owner of its workspace too, it is 404, as for a chat that does not exist.
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int	true	"Chat id"
//	@Param			before	query		int	false	"Only messages with an id below this one"
//	@Param			limit	query		int	false	"Messages on one page: 1 to 100, 50 by default"
//	@Success		200		{object}	response.Envelope{data=ChatDetail}
//	@Failure		400		{object}	response.Failure	"The id or before is not a positive integer, or limit is not 1 to 100"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404		{object}	response.Failure	"No such chat, someone else's chat, or the user is not in its workspace: all look the same"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/chat/{id} [get]
func (h *Handler) Get(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var q MessagesQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	chat, err := h.svc.Get(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, chat)
}

// Delete handles DELETE /chat/:id.
//
//	@Summary		Delete one of my chats
//	@Description	Deletes the chat with all its messages. Only the chat's own user may: for anyone else, the owner of its workspace too, it is 404, as for a chat that does not exist. Answers data.message "Chat deleted".
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Chat id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such chat, someone else's chat, or the user is not in its workspace: all look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/chat/{id} [delete]
func (h *Handler) Delete(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.Delete(c.Request.Context(), auth.MustCurrentUser(c).UserID, id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "Chat deleted"})
}
