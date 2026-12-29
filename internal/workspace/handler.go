package workspace

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the workspace endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Create handles POST /workspaces.
//
//	@Summary		Create a workspace
//	@Description	Creates a workspace owned by the signed-in user, who becomes its first member, with role owner. The name is trimmed of spaces.
//	@Tags			workspaces
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateWorkspaceRequest	true	"The new workspace"
//	@Success		201		{object}	response.Envelope{data=WorkspaceResponse}
//	@Failure		400		{object}	response.Failure	"The name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateWorkspaceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	ws, err := h.svc.Create(c.Request.Context(), auth.MustCurrentUser(c).UserID, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, ws)
}

// List handles GET /workspaces.
//
//	@Summary		List the signed-in user's workspaces
//	@Description	The workspaces the user is a member of, with their role in each, most recently updated first. A user without any gets an empty list.
//	@Tags			workspaces
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]WorkspaceResponse}
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces [get]
func (h *Handler) List(c *gin.Context) {
	list, err := h.svc.List(c.Request.Context(), auth.MustCurrentUser(c).UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// Overview handles GET /workspaces/:id/overview.
//
//	@Summary		Get a workspace's overview
//	@Description	The workspace, how much it holds, and its 10 newest workbenches, resources, quizzes and flashcard sets, newest first. counts.chats is the signed-in user's own chats only: a chat is private. Any member may see it.
//	@Tags			workspaces
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workspace id"
//	@Success		200	{object}	response.Envelope{data=OverviewResponse}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/overview [get]
func (h *Handler) Overview(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	ov, err := h.svc.Overview(c.Request.Context(), auth.MustCurrentUser(c).UserID, id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, ov)
}

// Update handles PATCH /workspaces/:id, which renames the workspace.
//
//	@Summary		Rename a workspace
//	@Description	Changes the workspace's name, trimmed of spaces. The owner and editors may.
//	@Tags			workspaces
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int						true	"Workspace id"
//	@Param			body	body		UpdateWorkspaceRequest	true	"The new name"
//	@Success		200		{object}	response.Envelope{data=WorkspaceResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not rename it"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id} [patch]
func (h *Handler) Update(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req UpdateWorkspaceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	ws, err := h.svc.Rename(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, ws)
}

// Delete handles DELETE /workspaces/:id.
//
//	@Summary		Delete a workspace
//	@Description	Deletes the workspace and everything in it. Only its owner may. Answers data.message "Workspace deleted".
//	@Tags			workspaces
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workspace id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is an editor or a member, who may not delete it"
//	@Failure		404	{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id} [delete]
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
	response.OK(c, response.Message{Message: "Workspace deleted"})
}
