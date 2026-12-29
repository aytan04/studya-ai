package settings

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the settings endpoints. Mount it with RegisterRoutes.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// GetProfile handles GET /settings/profile. It must run behind RequireAuth.
//
//	@Summary		Get the signed-in user's profile
//	@Description	The account of the access token's user, for the settings page: the same as GET /api/v1/auth/me.
//	@Tags			settings
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=user.Response}
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"User not found: the account was deleted, though the token is still valid"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/settings/profile [get]
func (h *Handler) GetProfile(c *gin.Context) {
	p, err := h.svc.Profile(c.Request.Context(), auth.MustCurrentUser(c).UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, p)
}

// UpdateProfile handles PATCH /settings/profile. It must run behind RequireAuth.
//
//	@Summary		Update the signed-in user's profile
//	@Description	Changes the fields the body sends; for now only the name, trimmed of spaces. The email cannot change here: a new address must be verified first.
//	@Tags			settings
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		UpdateProfileRequest	true	"The fields to change"
//	@Success		200		{object}	response.Envelope{data=user.Response}
//	@Failure		400		{object}	response.Failure	"Nothing to update, the name is empty or over 100 characters, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404		{object}	response.Failure	"User not found: the account was deleted, though the token is still valid"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/settings/profile [patch]
func (h *Handler) UpdateProfile(c *gin.Context) {
	var req UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	p, err := h.svc.UpdateProfile(c.Request.Context(), auth.MustCurrentUser(c).UserID, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, p)
}
