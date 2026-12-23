package workbench

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the workbench endpoints. Their field
// names are the ones the Nextudy frontend reads, and times go out in UTC.

// CreateWorkbenchRequest is the body of POST /workbenches. The service trims
// the name, and refuses it if nothing is left.
type CreateWorkbenchRequest struct {
	WorkspaceID int64  `json:"workspaceId" binding:"required,gt=0"`
	Name        string `json:"name" binding:"required,max=100"`
}

// ListWorkbenchesQuery is the query of GET /workbenches?workspaceId=, which
// the handler binds with c.ShouldBindQuery.
type ListWorkbenchesQuery struct {
	WorkspaceID int64 `form:"workspaceId" binding:"required,gt=0"`
}

// RenameWorkbenchRequest is the body of PATCH /workbenches/:id, trimmed like
// CreateWorkbenchRequest's name.
type RenameWorkbenchRequest struct {
	Name string `json:"name" binding:"required,max=100"`
}

// SetResourcesRequest is the body of PUT /workbenches/:id/resources: the whole
// new list. On a slice, "required" refuses only a missing one (nil), not an
// empty one: so {"resourceIds": []} passes and unlinks everything, while {}
// and {"resourceIds": null} get 400. dive,gt=0 checks each id.
type SetResourcesRequest struct {
	ResourceIDs []int64 `json:"resourceIds" binding:"required,dive,gt=0"`
}

// WorkbenchResponse is a workbench as the API sends one. CreatedByID is null
// once the user who made it has deleted their account.
type WorkbenchResponse struct {
	ID            int64     `json:"id"`
	WorkspaceID   int64     `json:"workspaceId"`
	Name          string    `json:"name"`
	ResourceCount int64     `json:"resourceCount"`
	CreatedByID   *int64    `json:"createdById"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// ResourceSummary is a resource linked to a workbench, as the API sends it:
// what the frontend shows, and none of the internal columns.
type ResourceSummary struct {
	ID               int64     `json:"id"`
	OriginalName     string    `json:"originalName"`
	MimeType         string    `json:"mimeType"`
	SizeBytes        int64     `json:"sizeBytes"`
	ExtractionStatus string    `json:"extractionStatus"`
	CreatedAt        time.Time `json:"createdAt"`
}

func toResponse(w db.ListWorkbenchesRow) WorkbenchResponse {
	return WorkbenchResponse{
		ID:            w.ID,
		WorkspaceID:   w.WorkspaceID,
		Name:          w.Name,
		ResourceCount: w.ResourceCount,
		CreatedByID:   w.CreatedByID,
		CreatedAt:     w.CreatedAt.UTC(),
		UpdatedAt:     w.UpdatedAt.UTC(),
	}
}

// toSummaries never returns nil, so no resources go out as [], not null.
func toSummaries(rows []db.ListWorkbenchResourcesRow) []ResourceSummary {
	list := make([]ResourceSummary, 0, len(rows))
	for _, r := range rows {
		list = append(list, ResourceSummary{
			ID:               r.ID,
			OriginalName:     r.OriginalName,
			MimeType:         r.MimeType,
			SizeBytes:        r.SizeBytes,
			ExtractionStatus: r.ExtractionStatus,
			CreatedAt:        r.CreatedAt.UTC(),
		})
	}
	return list
}
