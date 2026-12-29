package resource

import (
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/httpx"
	"github.com/aytan04/studya/internal/response"
)

// Handler serves the resource endpoints. Mount it with RegisterRoutes: every
// handler must run behind RequireAuth.
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// uploadTimeout is how long one upload may take to be read and answered. The
// server's own limits (30 s to read a request, 60 s to answer it: see
// server.NewHTTPServer) suit JSON, not a 20 MB file on a slow connection.
const uploadTimeout = 10 * time.Minute

// Upload handles POST /resources/upload?workspaceId=.
//
//	@Summary		Upload a file
//	@Description	Saves a file in the workspace: a PDF, PNG, JPG, WEBP, TXT or MD file, sent as multipart/form-data in the form field "file". Its type is decided by its first bytes, which must match its extension. The owner and editors may. A workspace holds at most 200 files.
//	@Tags			resources
//	@Accept			multipart/form-data
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int		true	"Workspace id"
//	@Param			file		formData	file	true	"PDF, PNG, JPG, WEBP, TXT or MD (max 20 MB)"
//	@Success		201			{object}	response.Envelope{data=ResourceResponse}
//	@Failure		400			{object}	response.Failure	"The workspaceId is not a positive integer, there is no file in the form field \"file\", the body is not valid multipart, or the upload did not finish"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403			{object}	response.Failure	"The user is a member, who may not upload"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		409			{object}	response.Failure	"The workspace holds 200 files already"
//	@Failure		413			{object}	response.Failure	"The file is larger than MAX_UPLOAD_MB"
//	@Failure		415			{object}	response.Failure	"Not an allowed type, the first bytes do not match the extension, or a text file that is not UTF-8"
//	@Failure		429			{object}	response.Failure	"Too many requests: 30 uploads an hour per user"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resources/upload [post]
func (h *Handler) Upload(c *gin.Context) {
	var q WorkspaceQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		response.Error(c, err)
		return
	}
	allowTime(c, uploadTimeout)
	part, err := filePart(c.Request)
	if err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Upload(c.Request.Context(), auth.MustCurrentUser(c).UserID, q.WorkspaceID, part.FileName(), uploadBody{part})
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, res)
}

// List handles GET /resources?workspaceId=.
//
//	@Summary		List a workspace's files
//	@Description	The files of the workspace, newest first. Any member may see them. A workspace without any gives an empty list.
//	@Tags			resources
//	@Produce		json
//	@Security		BearerAuth
//	@Param			workspaceId	query		int	true	"Workspace id"
//	@Success		200			{object}	response.Envelope{data=[]ResourceResponse}
//	@Failure		400			{object}	response.Failure	"The workspaceId is missing or not a positive integer"
//	@Failure		401			{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404			{object}	response.Failure	"No such workspace, or the user is not a member of it: the two look the same"
//	@Failure		429			{object}	response.Failure	"Too many requests"
//	@Failure		500			{object}	response.Failure
//	@Failure		503			{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resources [get]
func (h *Handler) List(c *gin.Context) {
	var q WorkspaceQuery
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

// Content handles GET /resources/:id/content.
//
//	@Summary		Get a file's text
//	@Description	How the extraction of the file's text went, and the text as HTML (escaped: safe to show). html is null until extractionStatus is "done", and for a file without text, like an image or a PDF of scanned pages: hasText tells which. extractionError is the reason when extractionStatus is "failed". aiReady is true when the AI features can use the file. Any member may see it. While extractionStatus is "pending" or "processing", poll this route every 2–3 seconds.
//	@Tags			resources
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Resource id"
//	@Success		200	{object}	response.Envelope{data=ContentResponse}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		404	{object}	response.Failure	"No such resource, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resources/{id}/content [get]
func (h *Handler) Content(c *gin.Context) {
	id, err := httpx.ParamID(c, "id")
	if err != nil {
		response.Error(c, err)
		return
	}
	content, err := h.svc.Content(c.Request.Context(), auth.MustCurrentUser(c).UserID, id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, content)
}

// Delete handles DELETE /resources/:id.
//
//	@Summary		Delete a file
//	@Description	Deletes the resource's row and its file, and its links to workbenches and groups. The owner and editors may. Answers data.message "Resource deleted".
//	@Tags			resources
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		int	true	"Resource id"
//	@Success		200	{object}	response.Envelope{data=response.Message}
//	@Failure		400	{object}	response.Failure	"The id is not a positive integer"
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		403	{object}	response.Failure	"The user is a member, who may not delete it"
//	@Failure		404	{object}	response.Failure	"No such resource, or the user is not in its workspace: the two look the same"
//	@Failure		429	{object}	response.Failure	"Too many requests"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down, so the token cannot be checked against the blocklist"
//	@Router			/api/v1/resources/{id} [delete]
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
	response.OK(c, response.Message{Message: "Resource deleted"})
}

// allowTime gives the request d, from now, to be read and answered, past the
// server's own deadlines. Where the writer cannot do that (a test's
// recorder), the server's deadlines stay.
func allowTime(c *gin.Context, d time.Duration) {
	rc := http.NewResponseController(c.Writer)
	deadline := time.Now().Add(d)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}

// filePart finds the file in the multipart body: the first part named "file"
// that has a file name. Other parts are skipped. It reads the body as it goes,
// and the caller reads the file from the part: c.FormFile would first copy the
// whole file to memory or to a temp file.
func filePart(r *http.Request) (*multipart.Part, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, noFile() // not multipart/form-data
	}
	for {
		part, err := mr.NextPart()
		// io.EOF itself is the form's end. A body that ends too early gives an
		// error that only wraps io.EOF, so errors.Is would not tell them apart.
		if err == io.EOF {
			return nil, noFile()
		}
		if err != nil {
			return nil, bodyError(err)
		}
		if part.FormName() == "file" && part.FileName() != "" {
			return part, nil
		}
	}
}

// noFile is the answer to an upload whose body holds no file.
func noFile() error {
	return response.BadRequest("No file uploaded (form field 'file')")
}

// errBrokenForm is the cause logged for a form that the multipart reader
// cannot read. Its own errors can quote a line of the body ("expecting a new
// Part; got line …"), and the request log prints the cause: no part of an
// upload may reach the log.
var errBrokenForm = errors.New("the multipart form is malformed")

// bodyError is the answer to a body that cannot be read: the client's
// mistake, or its connection broke. Past the body limit, the
// *http.MaxBytesError stays as it is, for response.FromError to make it 413.
// The cause keeps its text only when that cannot hold any of the body: the
// body ended too early, or the connection failed.
func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err
	}
	var netErr net.Error
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.As(err, &netErr) {
		err = errBrokenForm
	}
	return &response.AppError{Status: http.StatusBadRequest, Message: "The upload did not finish: send the file again", Err: err}
}

// uploadBody is the file of an upload, read from its part. A read that fails
// is the client's doing (its connection broke, or the body ended early), so
// bodyError makes it a 400, not a 500. io.EOF is the file's end.
type uploadBody struct {
	r io.Reader
}

func (b uploadBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = bodyError(err)
	}
	return n, err
}
