package resource

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the resource endpoints. Their field
// names are the ones the Nextudy frontend reads, and times go out in UTC.

// WorkspaceQuery is the query of POST /resources/upload?workspaceId= and of
// GET /resources?workspaceId=, which the handlers bind with c.ShouldBindQuery.
type WorkspaceQuery struct {
	WorkspaceID int64 `form:"workspaceId" binding:"required,gt=0"`
}

// ResourceResponse is an uploaded file as the API sends it: what the frontend
// shows. It never holds the internal columns: not file_path (where the file
// is on the server), not the Gemini file, not the extracted text.
// UploadedByID is null once the user who uploaded it has deleted their
// account.
type ResourceResponse struct {
	ID               int64     `json:"id"`
	WorkspaceID      int64     `json:"workspaceId"`
	OriginalName     string    `json:"originalName"`
	MimeType         string    `json:"mimeType"`
	SizeBytes        int64     `json:"sizeBytes"`
	ExtractionStatus string    `json:"extractionStatus"`
	UploadedByID     *int64    `json:"uploadedById"`
	CreatedAt        time.Time `json:"createdAt"`
}

func toResponse(r db.ListResourcesRow) ResourceResponse {
	return ResourceResponse{
		ID:               r.ID,
		WorkspaceID:      r.WorkspaceID,
		OriginalName:     r.OriginalName,
		MimeType:         r.MimeType,
		SizeBytes:        r.SizeBytes,
		ExtractionStatus: r.ExtractionStatus,
		UploadedByID:     r.UploadedByID,
		CreatedAt:        r.CreatedAt.UTC(),
	}
}

// toResponses never returns nil, so no resources go out as [], not null.
func toResponses(rows []db.ListResourcesRow) []ResourceResponse {
	list := make([]ResourceResponse, 0, len(rows))
	for _, r := range rows {
		list = append(list, toResponse(r))
	}
	return list
}
