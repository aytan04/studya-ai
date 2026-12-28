package workspace

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the workspace endpoints. Their field
// names are the ones the Nextudy frontend reads: do not rename them. Times go
// out in UTC, like the timestamp in error bodies.

// CreateWorkspaceRequest is the body of POST /workspaces. The service trims
// the name, and refuses it if nothing is left.
type CreateWorkspaceRequest struct {
	Name string `json:"name" binding:"required,max=100"`
}

// UpdateWorkspaceRequest is the body of PATCH /workspaces/:id. The name is
// all it can change for now, trimmed like CreateWorkspaceRequest's.
type UpdateWorkspaceRequest struct {
	Name string `json:"name" binding:"required,max=100"`
}

// WorkspaceResponse is a workspace as the API sends one: with the role in it
// of the user asking, and how many members it has. Create, List and Rename all
// send this.
type WorkspaceResponse struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	OwnerID     int64     `json:"ownerId"`
	Role        Role      `json:"role"`
	MemberCount int64     `json:"memberCount"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// OverviewResponse is what a workspace's page shows: the workspace, how much
// it holds, and the newest things in it.
type OverviewResponse struct {
	Workspace      WorkspaceResponse  `json:"workspace"`
	Counts         CountsResponse     `json:"counts"`
	RecentActivity []ActivityResponse `json:"recentActivity"`
}

// CountsResponse is how much a workspace holds. Questions and chats are those
// of all its workbenches; chats only the signed-in user's own, since a chat
// is private.
type CountsResponse struct {
	Members       int64 `json:"members"`
	Workbenches   int64 `json:"workbenches"`
	Resources     int64 `json:"resources"`
	Questions     int64 `json:"questions"`
	Quizzes       int64 `json:"quizzes"`
	FlashcardSets int64 `json:"flashcardSets"`
	Chats         int64 `json:"chats"`
}

// ActivityResponse is one of the newest things in a workspace. Type is
// "workbench", "resource", "quiz" or "flashcard_set", and Title its name.
type ActivityResponse struct {
	Type      string    `json:"type"`
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
}

func toResponse(r db.ListWorkspacesForUserRow) WorkspaceResponse {
	return WorkspaceResponse{
		ID:          r.ID,
		Name:        r.Name,
		OwnerID:     r.OwnerID,
		Role:        Role(r.Role),
		MemberCount: r.MemberCount,
		CreatedAt:   r.CreatedAt.UTC(),
		UpdatedAt:   r.UpdatedAt.UTC(),
	}
}

func toCounts(c db.GetWorkspaceCountsRow) CountsResponse {
	return CountsResponse{
		Members:       c.Members,
		Workbenches:   c.Workbenches,
		Resources:     c.Resources,
		Questions:     c.Questions,
		Quizzes:       c.Quizzes,
		FlashcardSets: c.FlashcardSets,
		Chats:         c.Chats,
	}
}

// toActivity never returns nil, so no activity goes out as [], not null.
func toActivity(rows []db.ListRecentActivityRow) []ActivityResponse {
	items := make([]ActivityResponse, 0, len(rows))
	for _, r := range rows {
		items = append(items, ActivityResponse{Type: r.Type, ID: r.ID, Title: r.Title, CreatedAt: r.CreatedAt.UTC()})
	}
	return items
}
