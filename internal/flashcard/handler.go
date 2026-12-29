package flashcard

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the flashcard endpoints. Mount it with RegisterRoutes:
// every handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Generate handles POST /flashcards/sets.
//
//	@Summary		Generate a flashcard set with AI
//	@Description	Asks the AI for flashcards from the files of the workspace, saves them as a new set, and answers with the set and its cards, in the AI's order (positions 0, 1, 2, …), with how many were requested and created. The owner and editors may. The files are those linked to one workbench of the workspace (workbenchId), or some resources of the workspace (resourceIds, at most 10): send exactly one of the two. By default 20 cards (count: 5 to 50), in the language of the files. Without a title, the model suggests one; the model always writes the description. Cards that break the rules, or repeat a front, are left out; when too few are left, the AI is asked once more. Created may be lower than requested: that is no error. One generation per user and workspace at a time. Each user has 10 AI generations an hour, questions and flashcards together, counted only once the checks before them pass. It may take up to 90 seconds.
//	@Tags			flashcards
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		GenerateRequest	true	"The workspace, the files, and how many cards of which kind"
//	@Success		201		{object}	response.Envelope{data=GenerateResponse}
//	@Failure		400		{object}	response.Failure	"A value is not valid; both or neither of workbenchId and resourceIds; a resource that is not the workspace's; no linked files, none of them can be read, or more than 10"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not generate flashcards"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it; or the workbench is not the workspace's: each pair looks the same"
//	@Failure		409		{object}	response.Failure	"Some files are still being processed, or this user's set is already being generated in this workspace"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, more than 10 AI generations in an hour, or the AI's free limit is reached: see Retry-After"
//	@Failure		500		{object}	response.Failure
//	@Failure		502		{object}	response.Failure	"The AI's answer could not be used, or it refused the request: nothing is saved"
//	@Failure		503		{object}	response.Failure	"The AI is not configured or not available, or Redis is down"
//	@Failure		504		{object}	response.Failure	"The AI took too long"
//	@Router			/api/v1/flashcards/sets [post]
func (h *Handler) Generate(c *gin.Context) {
	var req GenerateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	generated, err := h.svc.Generate(c.Request.Context(), auth.MustCurrentUser(c).UserID, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, generated)
}

// List handles GET /flashcards/sets?workspaceId=.
//
//	@Summary		List a workspace's flashcard sets
//	@Description	The flashcard sets of the workspace, the most recently changed first (a change of a card changes its set), each with how many cards it has. Any member may see them. A workspace without any gives an empty list.
//	@Tags			flashcards
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int	true	"Workspace id"
//	@Success		200			{object}	response.Envelope{data=[]SetResponse}
//	@Failure		400			{object}	response.Failure	"The workspaceId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/sets [get]
func (h *Handler) List(c *gin.Context) {
	var q ListQuery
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

// Get handles GET /flashcards/sets/:id.
//
//	@Summary		Get a flashcard set with its cards
//	@Description	The set and its cards, by position, then id. Any member may see it.
//	@Tags			flashcards
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Flashcard set id"
//	@Success		200	{object}	response.Envelope{data=SetDetail}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such set, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/sets/{id} [get]
func (h *Handler) Get(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	set, err := h.svc.Get(c.Request.Context(), auth.MustCurrentUser(c).UserID, id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, set)
}

// UpdateSet handles PATCH /flashcards/sets/:id.
//
//	@Summary		Rename a flashcard set
//	@Description	Changes the title or the description, or both; a field that is left out stays. Both are trimmed of spaces, and the title must not be empty then. A body without any field is a 400 "Nothing to update". The owner and editors may.
//	@Tags			flashcards
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Flashcard set id"
//	@Param			body	body		UpdateSetRequest	true	"The fields to change"
//	@Success		200		{object}	response.Envelope{data=SetResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the title is over 200 characters or empty once trimmed, the description is over 1000 characters, nothing to update, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not edit flashcards"
//	@Failure		404		{object}	response.Failure	"No such set, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/sets/{id} [patch]
func (h *Handler) UpdateSet(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req UpdateSetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	set, err := h.svc.UpdateSet(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, set)
}

// DeleteSet handles DELETE /flashcards/sets/:id.
//
//	@Summary		Delete a flashcard set
//	@Description	Deletes the set, and with it all its cards. The owner and editors may. Answers data.message "Flashcard set deleted".
//	@Tags			flashcards
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Flashcard set id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete flashcards"
//	@Failure		404	{object}	response.Failure	"No such set, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/sets/{id} [delete]
func (h *Handler) DeleteSet(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.DeleteSet(c.Request.Context(), auth.MustCurrentUser(c).UserID, id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "Flashcard set deleted"})
}

// AddCard handles POST /flashcards/sets/:id/cards.
//
//	@Summary		Add a card to a flashcard set
//	@Description	Puts a card that the user writes at the end of the set. The front must be 3 to 300 characters, the back 1 to 1000, both trimmed, and the two must differ. Its front may not be the front of another card of the set (case, spaces and punctuation do not count). A set holds at most 200 cards. The owner and editors may.
//	@Tags			flashcards
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int				true	"Flashcard set id"
//	@Param			body	body		AddCardRequest	true	"The card"
//	@Success		201		{object}	response.Envelope{data=CardResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, the front or the back is missing or breaks a rule, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not add cards"
//	@Failure		404		{object}	response.Failure	"No such set, or the user is not in its workspace: the two look the same"
//	@Failure		409		{object}	response.Failure	"The set has a card with the same front, or has 200 cards already"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/sets/{id}/cards [post]
func (h *Handler) AddCard(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req AddCardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	card, err := h.svc.AddCard(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, card)
}

// UpdateCard handles PATCH /flashcards/cards/:id.
//
//	@Summary		Edit or move a card
//	@Description	Changes the fields that the body holds; the others stay. The card that results must follow the rules: a front of 3 to 300 characters, a back of 1 to 1000, both trimmed, and the two different; its front may not be the front of another card of the set. position moves the card to that place in the set, from 0 (past the last card: the end), and numbers the set's cards 0, 1, 2, … again. A body without any field is a 400 "Nothing to update". The owner and editors may.
//	@Tags			flashcards
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Card id"
//	@Param			body	body		UpdateCardRequest	true	"The fields to change"
//	@Success		200		{object}	response.Envelope{data=CardResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, a value is not valid, the card would break a rule, nothing to update, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not edit cards"
//	@Failure		404		{object}	response.Failure	"No such card, or the user is not in its workspace: the two look the same"
//	@Failure		409		{object}	response.Failure	"Another card of the set has the same front"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/cards/{id} [patch]
func (h *Handler) UpdateCard(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req UpdateCardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	card, err := h.svc.UpdateCard(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, card)
}

// DeleteCard handles DELETE /flashcards/cards/:id.
//
//	@Summary		Delete a card
//	@Description	Deletes the card. The other cards keep their places. The owner and editors may. Answers data.message "Flashcard deleted".
//	@Tags			flashcards
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Card id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete cards"
//	@Failure		404	{object}	response.Failure	"No such card, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/flashcards/cards/{id} [delete]
func (h *Handler) DeleteCard(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.DeleteCard(c.Request.Context(), auth.MustCurrentUser(c).UserID, id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, response.Message{Message: "Flashcard deleted"})
}
