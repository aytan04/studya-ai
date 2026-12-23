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
// EVERY service method that touches workspace data must check access first.
// A route that names the workspace (a workspace id in the path, the body or
// the query) calls Require, or, for a list query, filters by membership in
// SQL (as ListWorkspacesForUser does). A route that names a row of a
// workspace by the row's own id (PATCH /workbenches/:id) uses the child-row
// pattern instead: see CheckRole.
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
	if err := CheckRole(role, p); err != nil {
		return "", err
	}
	return role, nil
}

// CheckRole returns 403 "You don't have permission to do this" when role may
// not do p, and nil when it may.
//
// It is the second step of the child-row pattern, for a route that names a
// row of a workspace by the row's own id: a workbench today, and later a
// resource, a question, a quiz, a flashcard set or a chat. Such a route does
// not know the workspace, so it cannot call Require. Instead:
//
//  1. One query finds the row together with the caller's role: it joins
//     workspace_members on the row's workspace_id and the caller's user_id
//     (GetWorkbenchForUser in queries/workbenches.sql is the model). No row
//     means the row does not exist, or the caller is not in its workspace.
//     Both get the same 404, named after the row ("Workbench not found"),
//     never "Workspace not found": so an outsider cannot learn that the id
//     exists, nor that it belongs to some workspace.
//  2. CheckRole(role, p) with the role that query found.
//
// The queries that then change the row check the role again in SQL.
func CheckRole(role Role, p Permission) error {
	if !role.Can(p) {
		return response.Forbidden("You don't have permission to do this")
	}
	return nil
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
