package workspace

import (
	"context"
	"errors"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
)

// ErrMemberNotFound: there is no member with that id in the workspace, or a
// write found only the owner's row, which the queries never change. The
// MemberService turns it into 404 "Member not found".
var ErrMemberNotFound = errors.New("member not found")

// NewMemberRepository returns the MemberRepository on conn. It is the same
// struct that NewRepository returns: one type runs every workspace query.
func NewMemberRepository(conn database.Conn) MemberRepository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) ListMembers(ctx context.Context, workspaceID int64) ([]db.ListMembersRow, error) {
	return r.q.ListMembers(ctx, workspaceID)
}

// GetMember gives ErrMemberNotFound when the workspace has no member with
// that id.
func (r queriesRepository) GetMember(ctx context.Context, workspaceID, memberID int64) (db.ListMembersRow, error) {
	m, err := r.q.GetMember(ctx, db.GetMemberParams{ID: memberID, WorkspaceID: workspaceID})
	// The conversion compiles only while both queries return the same columns.
	return db.ListMembersRow(m), noRowsAs(err, ErrMemberNotFound)
}

// UpdateMemberRole gives ErrMemberNotFound when there is no such member in
// the workspace, the member is the owner, or role is owner.
func (r queriesRepository) UpdateMemberRole(ctx context.Context, workspaceID, memberID int64, role Role) (db.WorkspaceMember, error) {
	m, err := r.q.UpdateMemberRole(ctx, db.UpdateMemberRoleParams{ID: memberID, WorkspaceID: workspaceID, Role: string(role)})
	return m, noRowsAs(err, ErrMemberNotFound)
}

// DeleteMember gives ErrMemberNotFound when it deleted nothing: there is no
// such member in the workspace, or the member is the owner.
func (r queriesRepository) DeleteMember(ctx context.Context, workspaceID, memberID int64) error {
	n, err := r.q.DeleteMember(ctx, db.DeleteMemberParams{ID: memberID, WorkspaceID: workspaceID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrMemberNotFound
	}
	return nil
}

// DeleteOwnMembership gives ErrNotMember when it deleted nothing: the user is
// not a member of the workspace, or is its owner.
func (r queriesRepository) DeleteOwnMembership(ctx context.Context, workspaceID, userID int64) error {
	n, err := r.q.DeleteOwnMembership(ctx, db.DeleteOwnMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotMember
	}
	return nil
}
