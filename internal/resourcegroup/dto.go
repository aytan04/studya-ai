package resourcegroup

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the resource group endpoints. Their
// field names are the ones the Nextudy frontend reads, and times go out in
// UTC.

// CreateGroupRequest is the body of POST /resource-groups. The service trims
// the name, and refuses it if nothing is left.
type CreateGroupRequest struct {
	WorkspaceID int64  `json:"workspaceId" binding:"required,gt=0"`
	Name        string `json:"name" binding:"required,max=100"`
}

// ListGroupsQuery is the query of GET /resource-groups?workspaceId=, which the
// handler binds with c.ShouldBindQuery.
type ListGroupsQuery struct {
	WorkspaceID int64 `form:"workspaceId" binding:"required,gt=0"`
}

// RenameGroupRequest is the body of PATCH /resource-groups/:id, trimmed like
// CreateGroupRequest's name.
type RenameGroupRequest struct {
	Name string `json:"name" binding:"required,max=100"`
}

// GroupResponse is a group as the API sends one: ResourceIDs are the ids of
// its resources, smallest first, and [] (never null) when it has none.
type GroupResponse struct {
	ID          int64     `json:"id"`
	WorkspaceID int64     `json:"workspaceId"`
	Name        string    `json:"name"`
	ResourceIDs []int64   `json:"resourceIds"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func toResponse(g db.ListGroupsRow) GroupResponse {
	ids := g.ResourceIds
	if ids == nil {
		ids = []int64{}
	}
	return GroupResponse{
		ID:          g.ID,
		WorkspaceID: g.WorkspaceID,
		Name:        g.Name,
		ResourceIDs: ids,
		CreatedAt:   g.CreatedAt.UTC(),
		UpdatedAt:   g.UpdatedAt.UTC(),
	}
}

// toResponses never returns nil, so no groups go out as [], not null.
func toResponses(rows []db.ListGroupsRow) []GroupResponse {
	list := make([]GroupResponse, 0, len(rows))
	for _, g := range rows {
		list = append(list, toResponse(g))
	}
	return list
}
