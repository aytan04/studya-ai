package invite

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the invite endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Invite handles POST /workspaces/:id/invites.
//
//	@Summary		Invite someone to a workspace
//	@Description	Only the owner may. An email with an account becomes a member at once (status "added"). An email without one gets a link that works for 7 days (status "invited", with expiresAt); inviting it again sends a new link, and the old one stops working. Each user may invite 20 times an hour.
//	@Tags			invites
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int				true	"Workspace id"
//	@Param			body	body		InviteRequest	true	"Whom to invite, and as what"
//	@Success		201		{object}	response.Envelope{data=InviteResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the email or role is not valid, the body is not valid JSON, or the email is the owner's own"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is an editor or a member, who may not invite"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		409		{object}	response.Failure	"The email's account is a member already"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, or more than 20 invites in an hour"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/workspaces/{id}/invites [post]
func (h *Handler) Invite(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req InviteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Invite(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req.Email, req.Role)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, res)
}

// Accept handles POST /invites/accept.
//
//	@Summary		Accept an invite
//	@Description	Makes the signed-in user a member of the invite's workspace, with the invite's role. The token comes from the link in the invite email, and the user's email must be the one the invite was sent to. A link works once.
//	@Tags			invites
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		AcceptRequest	true	"The token from the link"
//	@Success		200		{object}	response.Envelope{data=AcceptResponse}
//	@Failure		400		{object}	response.Failure	"No such invite, or it expired or was used: the three look the same. Or the body is not valid"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The invite was sent to another email address"
//	@Failure		404		{object}	response.Failure	"The user's account no longer exists"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/invites/accept [post]
func (h *Handler) Accept(c *gin.Context) {
	var req AcceptRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Accept(c.Request.Context(), auth.MustCurrentUser(c).UserID, req.Token)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, res)
}
