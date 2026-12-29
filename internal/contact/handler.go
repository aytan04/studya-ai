package contact

import (
	"encoding/json"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"

	"github.com/aytan04/studya/internal/response"
)

// Handler serves POST /contact. Mount it with RegisterRoutes.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Send handles POST /contact. It needs no sign-in.
//
//	@Summary		Write to the team
//	@Description	The public contact form: it needs no sign-in. The message is saved, then emailed to the team's inbox, and a reply from there goes to the email given here. Each field is trimmed of the spaces at its ends, the name and the subject are put on one line, and the limits count the trimmed text. 3 messages an hour per IP.
//	@Tags			contact
//	@Accept			json
//	@Produce		json
//	@Param			body	body		MessageRequest	true	"The message"
//	@Success		200		{object}	response.Envelope{data=MessageResponse}
//	@Failure		400		{object}	response.Failure	"Validation failed (a field is missing, too long or too short, or the email is not valid), or the body is not valid JSON"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, or more than 3 messages in an hour from this IP"
//	@Failure		500		{object}	response.Failure
//	@Router			/api/v1/contact [post]
func (h *Handler) Send(c *gin.Context) {
	// Decoded without the checks of ShouldBindJSON: they run once, on the
	// clean text. So " ana@example.com " (a phone keyboard often adds the
	// space) is no invalid email, and a name of spaces is no name.
	var req MessageRequest
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil {
		response.Error(c, err)
		return
	}
	req = req.clean()
	if err := binding.Validator.ValidateStruct(&req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.Send(c.Request.Context(), req, c.ClientIP()); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, MessageResponse{Message: thanks})
}
