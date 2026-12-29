package workspace

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// MemberHandler serves the member endpoints. Mount it with
// RegisterMemberRoutes: every handler must run behind RequireAuth.
type MemberHandler struct {
	svc *MemberService
}

func NewMemberHandler(svc *MemberService) *MemberHandler {
	return &MemberHandler{svc: svc}
}

// List handles GET /workspaces/:id/members.
//
//	@Summary		List a workspace's members
//	@Description	The members with their name, email and role: the owner first, then the others in the order they joined. Any member may see them.
//	@Tags			members
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workspace id"
//	@Success		200	{object}	response.Envelope{data=[]MemberResponse}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/members [get]
func (h *MemberHandler) List(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.List(c.Request.Context(), auth.MustCurrentUser(c).UserID, id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// ChangeRole handles PATCH /workspaces/:id/members/:memberId.
//
//	@Summary		Change a member's role
//	@Description	Makes the member an editor or a member, and answers with the member. Only the owner may. The owner's own role cannot change, and nobody can be made an owner: there is no ownership transfer.
//	@Tags			members
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int					true	"Workspace id"
//	@Param			memberId	path		int					true	"Member id: memberId in the list, not the user id"
//	@Param			body		body		ChangeRoleRequest	true	"The new role"
//	@Success		200			{object}	response.Envelope{data=MemberResponse}
//	@Failure		400			{object}	response.Failure	"An id is not a positive integer, the role is not editor or member, the body is not valid JSON, or the member is the owner"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"The user is an editor or a member, who may not change roles"
//	@Failure		404			{object}	response.Failure	"Workspace not found: no such workspace, or the user is not in it. Member not found: the workspace has no member with that id"
//	@Failure		413			{object}	response.Failure	"Request body is too large"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/members/{memberId} [patch]
func (h *MemberHandler) ChangeRole(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	memberID, err := httpx.ParamID(c, "memberId")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req ChangeRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	m, err := h.svc.ChangeRole(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, memberID, req.Role)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, m)
}

// Remove handles DELETE /workspaces/:id/members/:memberId.
//
//	@Summary		Remove a member
//	@Description	Takes the member out of the workspace. Only the owner may, and the owner cannot be removed. Answers data.message "Member removed".
//	@Tags			members
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int	true	"Workspace id"
//	@Param			memberId	path		int	true	"Member id: memberId in the list, not the user id"
//	@Success		200			{object}	response.Envelope{data=response.Message}
//	@Failure		400			{object}	response.Failure	"An id is not a positive integer, or the member is the owner"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"The user is an editor or a member, who may not remove members"
//	@Failure		404			{object}	response.Failure	"Workspace not found: no such workspace, or the user is not in it. Member not found: the workspace has no member with that id"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/members/{memberId} [delete]
func (h *MemberHandler) Remove(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	memberID, err := httpx.ParamID(c, "memberId")
	if err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.Remove(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, memberID); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "Member removed"})
}

// Leave handles DELETE /workspaces/:id/members/me: the signed-in user leaves
// the workspace.
//
//	@Summary		Leave a workspace
//	@Description	Takes the signed-in user out of the workspace. Every member may leave but the owner, who can delete the workspace instead. Answers data.message "You left the workspace".
//	@Tags			members
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Workspace id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer, or the user is the owner"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/members/me [delete]
func (h *MemberHandler) Leave(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.Leave(c.Request.Context(), auth.MustCurrentUser(c).UserID, id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "You left the workspace"})
}
