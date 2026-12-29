package quiz

import (
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the quiz endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// Create handles POST /quizzes.
//
//	@Summary		Create a quiz
//	@Description	Makes a quiz in the workspace from questions of its workbenches, with the signed-in user as its creator. questionIds are the quiz's questions in their order: the first is question 1. Each may come only once, and there may be at most 100. The title is trimmed of spaces. All of it is made in one transaction: when an id is wrong, nothing is made. Answers with the quiz as GET /quizzes/{id} gives it, without the answers. The owner and editors may.
//	@Tags			quizzes
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateRequest	true	"The workspace, the title, and the questions in their order"
//	@Success		201		{object}	response.Envelope{data=QuizResponse}
//	@Failure		400		{object}	response.Failure	"The workspaceId is not a positive integer; the title is missing, empty once trimmed or over 200 characters; questionIds is missing or empty, has more than 100 ids, an id that is not a positive integer, an id twice, or an id that is not a question of the workspace; or the body is not valid JSON"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"The user is a member, who may not create quizzes"
//	@Failure		404		{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes [post]
func (h *Handler) Create(c *gin.Context) {
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	quiz, err := h.svc.Create(c.Request.Context(), auth.MustCurrentUser(c).UserID, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, quiz)
}

// List handles GET /quizzes?workspaceId=.
//
//	@Summary		List a workspace's quizzes
//	@Description	The quizzes of the workspace, newest first, each with how many questions it has, and the signed-in user's own attempts at it: how many, and the best percentage (null while there are none). Any member may see them. A workspace without any gives an empty list.
//	@Tags			quizzes
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int	true	"Workspace id"
//	@Success		200			{object}	response.Envelope{data=[]QuizSummary}
//	@Failure		400			{object}	response.Failure	"The workspaceId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes [get]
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

// Get handles GET /quizzes/:id.
//
//	@Summary		Get a quiz with its questions
//	@Description	The quiz and its questions in their order, without the correct answers and the explanations: what a student sees while answering. Any member may see it. withAnswers=true adds correctAnswer and explanation to each question; only the owner and editors may ask for that.
//	@Tags			quizzes
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int		true	"Quiz id"
//	@Param			withAnswers	query		bool	false	"Add the correct answers and the explanations (the owner and editors only)"
//	@Success		200			{object}	response.Envelope{data=QuizResponse}
//	@Failure		400			{object}	response.Failure	"The id is not a positive integer, or withAnswers is not true or false"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"withAnswers=true from a member, who may not see the answers"
//	@Failure		404			{object}	response.Failure	"No such quiz, or the user is not in its workspace: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes/{id} [get]
func (h *Handler) Get(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var q GetQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	quiz, err := h.svc.Get(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, q.WithAnswers)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, quiz)
}

// Submit handles POST /quizzes/:id/attempts.
//
//	@Summary		Submit an attempt at a quiz
//	@Description	Grades the answers and saves the attempt, with a copy of each question as it was graded, so the attempt never changes when a question is edited, regenerated or deleted later. Each answer names its question: the option's text for multiple choice, True or False (or doğru, yanlış) for true/false, the typed text for a short answer, which is compared without case, spaces or punctuation, with ı and i as one letter. A question with no answer, or an empty one, counts as skipped (answered false) and wrong: a quiz may be handed in half done. percentage is score*100/total, rounded half up. The answer shows every question with the correct answer and the explanation. Any member may take a quiz, 60 times an hour.
//	@Tags			quizzes
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int				true	"Quiz id"
//	@Param			body	body		SubmitRequest	true	"The answers, at most one for each question"
//	@Success		201		{object}	response.Envelope{data=AttemptResult}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer; answers is missing or has more than 100 items; a questionId is not a positive integer; an answer is over 500 characters; the body is not valid JSON; the quiz has no questions left; an answer is for a question that is not in this quiz; or a question has two answers"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404		{object}	response.Failure	"No such quiz, or the user is not in its workspace: the two look the same"
//	@Failure		413		{object}	response.Failure	"Request body is too large"
//	@Failure		429		{object}	response.Failure	"Too many requests, or more than 60 attempts in an hour: see Retry-After"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes/{id}/attempts [post]
func (h *Handler) Submit(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var req SubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, err)
		return
	}
	attempt, err := h.svc.Submit(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, attempt)
}

// ListAttempts handles GET /quizzes/:id/attempts.
//
//	@Summary		List attempts at a quiz
//	@Description	Attempts at the quiz, newest first, a page at a time (limit, 20 by default and at most 100, after the first offset), without their answers. Every member sees only their own attempts. all=true shows everyone's, each with its user's id and name: the owner and editors only.
//	@Tags			quizzes
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		int		true	"Quiz id"
//	@Param			all		query		bool	false	"Everyone's attempts, not only the user's own (the owner and editors only)"
//	@Param			limit	query		int		false	"Attempts on one page: 1 to 100, 20 by default"
//	@Param			offset	query		int		false	"Attempts before the page: 0 by default"
//	@Success		200		{object}	response.Envelope{data=[]AttemptSummary}
//	@Failure		400		{object}	response.Failure	"The id is not a positive integer; all is not true or false; limit is not 1 to 100; offset is not 0 to 1000000"
//	@Failure		401		{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403		{object}	response.Failure	"all=true from a member, who may see only their own attempts"
//	@Failure		404		{object}	response.Failure	"No such quiz, or the user is not in its workspace: the two look the same"
//	@Failure		429		{object}	response.Failure	"Too many requests"
//	@Failure		500		{object}	response.Failure
//	@Failure		503		{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes/{id}/attempts [get]
func (h *Handler) ListAttempts(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	var q AttemptsQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	list, err := h.svc.ListAttempts(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, list)
}

// GetAttempt handles GET /quizzes/:id/attempts/:attemptId.
//
//	@Summary		Get one attempt with its graded answers
//	@Description	The attempt and its answers in the quiz's order, each marked right or wrong, with the correct answer and the explanation. All of it comes from the copies the attempt saved: a question edited, regenerated or deleted later does not change it (a deleted one has questionId null). A member sees their own attempts; the owner and editors see anyone's. Someone else's attempt is 404 for a member, as is an attempt at another quiz: the same answer as for one that does not exist.
//	@Tags			quizzes
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		int	true	"Quiz id"
//	@Param			attemptId	path		int	true	"Attempt id"
//	@Success		200			{object}	response.Envelope{data=AttemptResult}
//	@Failure		400			{object}	response.Failure	"An id is not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"Quiz not found: no such quiz, or the user is not in its workspace. Attempt not found: no such attempt at this quiz, or a member asked for someone else's"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes/{id}/attempts/{attemptId} [get]
func (h *Handler) GetAttempt(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	attemptID, err := httpx.ParamID(c, "attemptId")
	if err != nil {
		response.Error(c, err)
		return
	}
	attempt, err := h.svc.GetAttempt(c.Request.Context(), auth.MustCurrentUser(c).UserID, id, attemptID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, attempt)
}

// Delete handles DELETE /quizzes/:id.
//
//	@Summary		Delete a quiz
//	@Description	Deletes the quiz, and with it every member's attempts at it: their scores are gone too. Its questions stay in their workbenches. The owner and editors may. Answers data.message "Quiz deleted".
//	@Tags			quizzes
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Quiz id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete quizzes"
//	@Failure		404	{object}	response.Failure	"No such quiz, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/quizzes/{id} [delete]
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
	response.OK(c, response.Message{Message: "Quiz deleted"})
}
