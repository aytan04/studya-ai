package workbench

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the workbench endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Create handles POST /workbenches.
//
//	@Summary		Create a workbench
//	@Description	Makes a workbench in the workspace, with the signed-in user as its creator. The owner and editors may. The name is trimmed of spaces.
//	@Tags			workbenches
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateWorkbenchRequest	true	"The workspace, and the new workbench's name"
//	@Success		201		{object}	response.Envelope{data=WorkbenchResponse}
//	@Failure		400		{object}	response.Failure	"The workspaceId is not a positive integer, the name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not create workbenches"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateWorkbenchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	w, err := h.svc.Create(c.Request.Context(), auth.MustCurrentUser(c).UserID, req.WorkspaceID, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, w)
}

// List handles GET /workbenches?workspaceId=.
//
//	@Summary		List a workspace's workbenches
//	@Description	The workbenches of the workspace, each with how many resources are linked to it, most recently updated first. Any member may see them. A workspace without any gives an empty list.
//	@Tags			workbenches
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int	true	"Workspace id"
//	@Success		200			{object}	response.Envelope{data=[]WorkbenchResponse}
//	@Failure		400			{object}	response.Failure	"The workspaceId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches [get]
func (h *Handler) List(c *gin.Context) {
	var q ListWorkbenchesQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.List(c.Request.Context(), auth.MustCurrentUser(c).UserID, q.WorkspaceID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// Rename handles PATCH /workbenches/:id.
//
//	@Summary		Rename a workbench
//	@Description	Changes the workbench's name, trimmed of spaces. The owner and editors may.
//	@Tags			workbenches
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int						true	"Workbench id"
//	@Param			body	body		RenameWorkbenchRequest	true	"The new name"
//	@Success		200		{object}	response.Envelope{data=WorkbenchResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not rename it"
//	@Failure		404		{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches/{id} [patch]
func (h *Handler) Rename(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req RenameWorkbenchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	w, err := h.svc.Rename(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, w)
}

// Delete handles DELETE /workbenches/:id.
//
//	@Summary		Delete a workbench
//	@Description	Deletes the workbench, with its questions and chats. Its resources stay. The owner and editors may. Answers data.message "Workbench deleted".
//	@Tags			workbenches
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workbench id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete it"
//	@Failure		404	{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches/{id} [delete]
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
	response.OK(c, response.Message{Message: "Workbench deleted"})
}

// ListResources handles GET /workbenches/:id/resources.
//
//	@Summary		List a workbench's resources
//	@Description	The resources linked to the workbench, by name. Any member may see them.
//	@Tags			workbenches
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workbench id"
//	@Success		200	{object}	response.Envelope{data=[]ResourceSummary}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches/{id}/resources [get]
func (h *Handler) ListResources(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.ListResources(c.Request.Context(), auth.MustCurrentUser(c).UserID, id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// SetResources handles PUT /workbenches/:id/resources.
//
//	@Summary		Replace a workbench's resources
//	@Description	Makes resourceIds the whole list of resources linked to the workbench, and answers with the new list. All of it changes, or nothing does. Repeated ids count once; at most 50; an empty list unlinks everything. The owner and editors may.
//	@Tags			workbenches
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Workbench id"
//	@Param			body	body		SetResourcesRequest	true	"The ids of every resource to link"
//	@Success		200		{object}	response.Envelope{data=[]ResourceSummary}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, resourceIds is missing or holds an id that is not positive, more than 50 resources, an id is not a resource of this workspace, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not change it"
//	@Failure		404		{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workbenches/{id}/resources [put]
func (h *Handler) SetResources(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req SetResourcesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.SetResources(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req.ResourceIDs)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}
