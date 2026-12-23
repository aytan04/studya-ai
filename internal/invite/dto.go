package invite

import (
	"time"

	"github.com/aytan04/studya/internal/workspace"
)

// The request and response bodies of the invite endpoints. Their field names
// are the ones the Nextudy frontend reads, and times go out in UTC.

// InviteRequest is the body of POST /workspaces/:id/invites. The service trims
// the email and puts it in lower case.
type InviteRequest struct {
	Email string         `json:"email" binding:"required,email,max=254"`
	Role  workspace.Role `json:"role" binding:"required,oneof=editor member"`
}

// What InviteResponse.Status says happened.
const (
	StatusAdded   = "added"   // the email has an account, which is a member now
	StatusInvited = "invited" // the email has no account: it got a link
)

// InviteResponse is what POST /workspaces/:id/invites answers. ExpiresAt,
// when the link stops working, is there for StatusInvited only.
type InviteResponse struct {
	Status    string         `json:"status"`
	Email     string         `json:"email"`
	Role      workspace.Role `json:"role"`
	ExpiresAt *time.Time     `json:"expiresAt,omitempty"`
}

// AcceptRequest is the body of POST /invites/accept: the token from the link in
// the invite email.
type AcceptRequest struct {
	Token string `json:"token" binding:"required,max=100"`
}

// AcceptResponse is what POST /invites/accept answers: the workspace the user
// is in now, and their role there, so the frontend can open it.
type AcceptResponse struct {
	WorkspaceID int64          `json:"workspaceId"`
	Role        workspace.Role `json:"role"`
}
