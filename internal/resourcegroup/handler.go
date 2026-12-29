package resourcegroup

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the resource group endpoints. Mount it with RegisterRoutes:
// every handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Create handles POST /resource-groups.
//
//	@Summary		Create a resource group
//	@Description	Makes a group in the workspace, with no resources in it. The owner and editors may. The name is trimmed of spaces.
//	@Tags			resource-groups
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateGroupRequest	true	"The workspace, and the new group's name"
//	@Success		201		{object}	response.Envelope{data=GroupResponse}
//	@Failure		400		{object}	response.Failure	"The workspaceId is not a positive integer, the name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not create groups"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	g, err := h.svc.Create(c.Request.Context(), auth.MustCurrentUser(c).UserID, req.WorkspaceID, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, g)
}

// List handles GET /resource-groups?workspaceId=.
//
//	@Summary		List a workspace's resource groups
//	@Description	The groups of the workspace, oldest first, each with the ids of its resources ([] for none). Any member may see them. A workspace without any gives an empty list.
//	@Tags			resource-groups
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int	true	"Workspace id"
//	@Success		200			{object}	response.Envelope{data=[]GroupResponse}
//	@Failure		400			{object}	response.Failure	"The workspaceId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups [get]
func (h *Handler) List(c *gin.Context) {
	var q ListGroupsQuery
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

// Rename handles PATCH /resource-groups/:id.
//
//	@Summary		Rename a resource group
//	@Description	Changes the group's name, trimmed of spaces. The owner and editors may.
//	@Tags			resource-groups
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Group id"
//	@Param			body	body		RenameGroupRequest	true	"The new name"
//	@Success		200		{object}	response.Envelope{data=GroupResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the name is missing, empty once trimmed or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not rename it"
//	@Failure		404		{object}	response.Failure	"No such group, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups/{id} [patch]
func (h *Handler) Rename(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req RenameGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	g, err := h.svc.Rename(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req.Name)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, g)
}

// Delete handles DELETE /resource-groups/:id.
//
//	@Summary		Delete a resource group
//	@Description	Deletes the group. The resources in it stay. The owner and editors may. Answers data.message "Resource group deleted".
//	@Tags			resource-groups
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Group id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete it"
//	@Failure		404	{object}	response.Failure	"No such group, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups/{id} [delete]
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
	response.OK(c, response.Message{Message: "Resource group deleted"})
}

// AddResource handles POST /resource-groups/:id/resources/:resourceId.
//
//	@Summary		Add a resource to a group
//	@Description	Puts the resource in the group, and answers with the group. Adding it twice is fine: it is in the group once. The resource must be in the group's workspace. The owner and editors may.
//	@Tags			resource-groups
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int	true	"Group id"
//	@Param			resourceId	path		int	true	"Resource id"
//	@Success		200			{object}	response.Envelope{data=GroupResponse}
//	@Failure		400			{object}	response.Failure	"An id is not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"The user is a member, who may not change it"
//	@Failure		404			{object}	response.Failure	"No such group, or the user is not in its workspace (Resource group not found); or no such resource in the group's workspace (Resource not found)"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups/{id}/resources/{resourceId} [post]
func (h *Handler) AddResource(c *gin.Context) {
	id, resourceID, ok := groupAndResource(c)
	if !ok {
		return
	}
	g, err := h.svc.AddResource(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, resourceID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, g)
}

// RemoveResource handles DELETE /resource-groups/:id/resources/:resourceId.
//
//	@Summary		Remove a resource from a group
//	@Description	Takes the resource out of the group, and answers with the group. A resource that is not in the group is fine. The resource itself stays. The owner and editors may.
//	@Tags			resource-groups
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int	true	"Group id"
//	@Param			resourceId	path		int	true	"Resource id"
//	@Success		200			{object}	response.Envelope{data=GroupResponse}
//	@Failure		400			{object}	response.Failure	"An id is not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"The user is a member, who may not change it"
//	@Failure		404			{object}	response.Failure	"No such group, or the user is not in its workspace: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resource-groups/{id}/resources/{resourceId} [delete]
func (h *Handler) RemoveResource(c *gin.Context) {
	id, resourceID, ok := groupAndResource(c)
	if !ok {
		return
	}
	g, err := h.svc.RemoveResource(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, resourceID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, g)
}

// groupAndResource reads the path's :id and :resourceId. When one is not a
// positive integer it answers 400 "Invalid id" itself, and ok is false.
func groupAndResource(c *gin.Context) (id, resourceID int64, ok bool) {
	id, err := httpx.ParamID(c, "id")
	if err == nil {
		resourceID, err = httpx.ParamID(c, "resourceId")
	}
	if err != nil {
		response.Error(c, err)
		return 0, 0, false
	}
	return id, resourceID, true
}
