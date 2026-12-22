// Package workspace handles workspaces, which hold the study material a group
// of users shares, and decides what each member may do in one (see Access).
package workspace

import (
	"context"
	"errors"
	"fmt"

	"github.com/aytan04/studya/internal/response"
)

// Role is what a member is in a workspace: the role column of
// workspace_members.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleMember Role = "member"
)

// Permission is something a role may or may not do in a workspace. The zero
// Permission is none of the three below, so one left unset is refused to
// every role.
type Permission int

const (
	// PermView: read anything in the workspace, take quizzes, use chat.
	PermView Permission = iota + 1
	// PermEdit: rename the workspace, create and edit workbenches, upload,
	// generate questions and flashcards, create quizzes.
	PermEdit
	// PermManage: delete the workspace, invite, change roles, remove members.
	PermManage
)

// allowed is who may do what: one row per permission, true for each role that
// may. The queries that change a workspace check these rules again in SQL
// (queries/workspaces.sql): a change here must be made there too.
var allowed = map[Permission]map[Role]bool{
	PermView:   {RoleOwner: true, RoleEditor: true, RoleMember: true},
	PermEdit:   {RoleOwner: true, RoleEditor: true},
	PermManage: {RoleOwner: true},
}

// Can reports whether r may do p. It reads the table above and asks no
// database. A role or permission it does not know may do nothing.
func (r Role) Can(p Permission) bool {
	return allowed[p][r]
}

// MembershipReader finds a user's role in a workspace: the one method Access
// needs, so tests can pass a fake. The Repository is one. A user who is not a
// member comes back as ErrNotMember.
type MembershipReader interface {
	GetMembership(ctx context.Context, workspaceID, userID int64) (Role, error)
}

// Access decides what a user may do in a workspace.
//
// EVERY service method that touches workspace data must call Require first,
// or, for a list query, filter by membership in SQL (as ListWorkspacesForUser
// does). Rows reached by their own id (a workbench, a question, …) will get a
// helper that finds the row's workspace_id first and then calls Require.
//
// Defence in depth: the queries that change or delete data check the rule
// again in SQL (DELETE … WHERE id = $1 AND owner_id = $2), so a bug in Go
// cannot change or delete someone else's data.
type Access struct {
	repo MembershipReader
}

func NewAccess(repo MembershipReader) *Access {
	return &Access{repo: repo}
}

// Require returns the user's role in the workspace if that role may do p.
//
// A user who is not a member gets 404, the same as for a workspace that does
// not exist: an outsider must not learn that the workspace exists, so not 403.
// A member whose role may not do p gets 403. Any other error is the
// database's, and a 500.
func (a *Access) Require(ctx context.Context, userID, workspaceID int64, p Permission) (Role, error) {
	role, err := a.repo.GetMembership(ctx, workspaceID, userID)
	if err != nil {
		return "", notFound(fmt.Errorf("get role of user %d in workspace %d: %w", userID, workspaceID, err))
	}
	if !role.Can(p) {
		return "", response.Forbidden("You don't have permission to do this")
	}
	return role, nil
}

// notFound turns ErrNotFound and ErrNotMember into the 404 the client gets,
// and returns any other error as it is, for a 500. A workspace that does not
// exist and one the user is not in get the same answer.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotMember) {
		return response.NotFound("Workspace not found")
	}
	return err
}
