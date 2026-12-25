package question

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the question endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Generate handles POST /questions.
//
//	@Summary		Generate questions with AI
//	@Description	Asks the AI for questions from the files linked to the workbench (at most 10 usable files), saves them, and answers with them, in the AI's order, with how many were requested and created. The owner and editors may. Only workbenchId is required: by default 10 questions, of every type, of mixed difficulty, in the language of the files. Questions that break the rules, or repeat one of the workbench, are left out; when too few are left, the AI is asked once more. Created may be lower than requested: that is no error. One generation per workbench at a time; each user may generate 10 times an hour, counted only once the checks before it pass. It may take up to 90 seconds.
//	@Tags			questions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		GenerateRequest	true	"The workbench, and how many questions of which kind"
//	@Success		201		{object}	response.Envelope{data=GenerateResponse}
//	@Failure		400		{object}	response.Failure	"A value is not valid, the workbench has no linked files, none of them could be read, or it has more than 10 usable files"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not generate questions"
//	@Failure		404		{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		409		{object}	response.Failure	"Some files are still being processed, or questions are already being generated for this workbench"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, more than 10 generations in an hour, or the AI's free limit is reached: see Retry-After"
//	@Failure		500		{object}	response.Failure
//	@Failure		502		{object}	response.Failure	"The AI's answer could not be used, or it refused the request: nothing is saved"
//	@Failure		503		{object}	response.Failure	"The AI is not configured or not available, or Redis is down"
//	@Failure		504		{object}	response.Failure	"The AI took too long"
//	@Router			/questions [post]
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

// List handles GET /questions?workbenchId=.
//
//	@Summary		List a workbench's questions
//	@Description	The questions of the workbench, oldest first, with their correct answers: this is the workbench's question bank, which every member may see. (The quizzes of day 15 hide the answers while a member answers them.) A workbench without any gives an empty list.
//	@Tags			questions
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workbenchId	query		int	true	"Workbench id"
//	@Success		200			{object}	response.Envelope{data=[]QuestionResponse}
//	@Failure		400			{object}	response.Failure	"The workbenchId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/questions [get]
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

// Update handles PATCH /questions/:id.
//
//	@Summary		Edit a question
//	@Description	Changes the fields that the body holds; the others stay. The question that results must follow the rules: a text of 10 to 1000 characters; a multiple_choice question has exactly 4 different options and its correct answer is one of them; a true_false one has the options True and False and one of them as its answer; a short_answer one has no options and an answer of 1 to 200 characters. A body without any field is a 400 "Nothing to update". The owner and editors may.
//	@Tags			questions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int				true	"Question id"
//	@Param			body	body		UpdateRequest	true	"The fields to change"
//	@Success		200		{object}	response.Envelope{data=QuestionResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, a value is not valid, nothing to update, the question would break the rules, or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not edit questions"
//	@Failure		404		{object}	response.Failure	"No such question, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/questions/{id} [patch]
func (h *Handler) Update(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req UpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	q, err := h.svc.Update(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, q)
}

// Delete handles DELETE /questions/:id.
//
//	@Summary		Delete a question
//	@Description	Deletes the question. Quizzes lose it, and past quiz attempts lose their answers to it. The owner and editors may. Answers data.message "Question deleted".
//	@Tags			questions
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Question id"
//	@Success		200	{object}	response.Envelope{data=object}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete questions"
//	@Failure		404	{object}	response.Failure	"No such question, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/questions/{id} [delete]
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
	response.OK(c, gin.H{"message": "Question deleted"})
}
