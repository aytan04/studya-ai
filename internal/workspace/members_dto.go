package workspace

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the member endpoints. As in dto.go, their
// field names are the ones the Nextudy frontend reads, and times go out in UTC.

// ChangeRoleRequest is the body of PATCH /workspaces/:id/members/:memberId.
// "owner" is refused like any other word: there is no ownership transfer in
// this project, so a workspace keeps the owner who created it, and nobody else
// can become one.
type ChangeRoleRequest struct {
	Role Role `json:"role" binding:"required,oneof=editor member"`
}

// MemberResponse is one member of a workspace as the API sends it. MemberID is
// the id of the membership (workspace_members.id), which the PATCH and DELETE
// routes take; UserID is the id of the user. List and ChangeRole send this.
type MemberResponse struct {
	MemberID int64     `json:"memberId"`
	UserID   int64     `json:"userId"`
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	Role     Role      `json:"role"`
	JoinedAt time.Time `json:"joinedAt"`
}

func toMemberResponse(r db.ListMembersRow) MemberResponse {
	return MemberResponse{
		MemberID: r.ID,
		UserID:   r.UserID,
		Name:     r.Name,
		Email:    r.Email,
		Role:     Role(r.Role),
		JoinedAt: r.JoinedAt.UTC(),
	}
}

// toMembers never returns nil, so an empty list goes out as [], not null.
func toMembers(rows []db.ListMembersRow) []MemberResponse {
	list := make([]MemberResponse, 0, len(rows))
	for _, r := range rows {
		list = append(list, toMemberResponse(r))
	}
	return list
}
