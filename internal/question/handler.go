package question

import (
	"errors"
	"io"
	"net/http"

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
//	@Router			/api/v1/questions [post]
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
//	@Router			/api/v1/questions [get]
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
//	@Router			/api/v1/questions/{id} [patch]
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

// Regenerate handles POST /questions/:id/regenerate.
//
//	@Summary		Replace a question with a new AI question
//	@Description	Asks the AI for one new question from the files linked to the question's workbench, and writes it over the old one, in place: the id stays, so the quizzes that use the question keep it. The new question has the type and difficulty that the body names, else the old one's, and the old one's language; it repeats neither the old question nor any other of the workbench. The body may be left out. When the AI's answer cannot be used, it is asked once more; still nothing usable is a 502, and the old question stays as it was. An edit of the question made meanwhile wins: 409. The owner and editors may. One regeneration per question at a time; each user may regenerate 30 times an hour, counted only once the checks before it pass. It may take up to 90 seconds.
//	@Tags			questions
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int					true	"Question id"
//	@Param			body	body		RegenerateRequest	false	"The teacher's wishes, and another type or difficulty"
//	@Success		200		{object}	response.Envelope{data=QuestionResponse}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer, a value is not valid, the body is not valid JSON, the workbench has no linked files, none of them could be read, or it has more than 10 usable files"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not regenerate questions"
//	@Failure		404		{object}	response.Failure	"No such question, or the user is not in its workspace: the two look the same"
//	@Failure		409		{object}	response.Failure	"Some files are still being processed, the question is already being regenerated, or it was changed while it was being regenerated"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, more than 30 regenerations in an hour, or the AI's free limit is reached: see Retry-After"
//	@Failure		500		{object}	response.Failure
//	@Failure		502		{object}	response.Failure	"The AI's answer could not be used, or it refused the request: the old question stays"
//	@Failure		503		{object}	response.Failure	"The AI is not configured or not available, or Redis is down"
//	@Failure		504		{object}	response.Failure	"The AI took too long"
//	@Router			/api/v1/questions/{id}/regenerate [post]
func (h *Handler) Regenerate(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	// The body may be left out: to the JSON decoder, an empty body is io.EOF.
	var req RegenerateRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		response.Error(c, err)
		return
	}
	q, err := h.svc.Regenerate(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, q)
}

// ExportPDF handles GET /questions/export/pdf?workbenchId=&answers=.
//
//	@Summary		Download a workbench's questions as a PDF
//	@Description	The workbench's questions, oldest first, as a PDF file to download (A4): its name, workspace, number of questions and date first, then each question with its type, difficulty and options. answers says where the correct answers go: end (the default) in an answer key on pages of their own after the questions, for printing a test; inline under each question, for studying; none nowhere. A workbench with more than 500 questions gets the first 500, and the PDF says so. Any member may. Each user may export 30 times an hour, counted only once the workbench has questions. Errors come as JSON, as on every route.
//	@Tags			questions
//	@Produce		application/pdf
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workbenchId	query		int					true	"Workbench id"
//	@Param			answers		query		string				false	"Where the answers go"	Enums(end, inline, none)
//	@Success		200			{file}		file				"The PDF, with Content-Disposition: attachment and the workbench's name as the file name"
//	@Failure		400			{object}	response.Failure	"The workbenchId is missing or not a positive integer, answers is not end, inline or none, or the workbench has no questions yet"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workbench, or the user is not in its workspace: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests, or more than 30 exports in an hour: see Retry-After"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"The PDF took too long to make, or Redis is down"
//	@Router			/api/v1/questions/export/pdf [get]
func (h *Handler) ExportPDF(c *gin.Context) {
	var q ExportQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	file, err := h.svc.ExportPDF(c.Request.Context(), auth.MustCurrentUser(c).UserID, q)
	if err != nil {
		response.Error(c, err)
		return
	}
	// The PDF itself, not the JSON envelope; c.Data sets Content-Length. It
	// holds the answers: no cache may keep it.
	c.Header("Content-Disposition", contentDisposition(file.Workbench))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/pdf", file.Data)
}

// Delete handles DELETE /questions/:id.
//
//	@Summary		Delete a question
//	@Description	Deletes the question. Quizzes lose it; past quiz attempts keep their answers to it, with a copy of the question. The owner and editors may. Answers data.message "Question deleted".
//	@Tags			questions
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Question id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete questions"
//	@Failure		404	{object}	response.Failure	"No such question, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/questions/{id} [delete]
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
	response.OK(c, response.Message{Message: "Question deleted"})
}
