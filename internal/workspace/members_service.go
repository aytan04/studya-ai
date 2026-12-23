package workspace

import (
	"context"
	"errors"
	"fmt"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// MemberRepository is what the MemberService needs from the database, so tests
// can pass a fake. A member it cannot find comes back as ErrMemberNotFound; a
// user who is not in the workspace, as ErrNotMember.
type MemberRepository interface {
	MembershipReader
	ListMembers(ctx context.Context, workspaceID int64) ([]db.ListMembersRow, error)
	GetMember(ctx context.Context, workspaceID, memberID int64) (db.ListMembersRow, error)
	UpdateMemberRole(ctx context.Context, workspaceID, memberID int64, role Role) (db.WorkspaceMember, error)
	DeleteMember(ctx context.Context, workspaceID, memberID int64) error
	DeleteOwnMembership(ctx context.Context, workspaceID, userID int64) error
}

// MemberService serves the members of a workspace. Like Service, every method
// calls Require first; see Access.
//
// Removing a member, or leaving, deletes only the workspace_members row. The
// user's chats stay in the database, but the user can no longer reach them:
// they are an outsider now, and the chat routes, like every route in a
// workspace, call Require first, which answers an outsider 404.
type MemberService struct {
	repo   MemberRepository
	access *Access
}

func NewMemberService(repo MemberRepository) *MemberService {
	return &MemberService{repo: repo, access: NewAccess(repo)}
}

// List returns the members of the workspace, the owner first. Any member may
// see them.
func (s *MemberService) List(ctx context.Context, userID, workspaceID int64) ([]MemberResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListMembers(ctx, workspaceID)
	if err != nil {
		return nil, memberNotFound(fmt.Errorf("list members of workspace %d: %w", workspaceID, err))
	}
	return toMembers(rows), nil
}

// ChangeRole makes a member an editor or a member, and returns them with the
// new role. Only the owner may. Require comes first, so an outsider learns
// nothing from a bad role either.
func (s *MemberService) ChangeRole(ctx context.Context, userID, workspaceID, memberID int64, role Role) (MemberResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, PermManage); err != nil {
		return MemberResponse{}, err
	}
	// The handler's binding has refused any other role already; this check is
	// for a caller that skips the handler. "owner" is refused too: there is no
	// ownership transfer in this project.
	if role != RoleEditor && role != RoleMember {
		return MemberResponse{}, response.BadRequest("Role must be editor or member")
	}
	target, err := s.target(ctx, workspaceID, memberID)
	if err != nil {
		return MemberResponse{}, err
	}
	if Role(target.Role) == RoleOwner {
		return MemberResponse{}, response.BadRequest("The owner's role cannot be changed")
	}
	updated, err := s.repo.UpdateMemberRole(ctx, workspaceID, memberID, role)
	if err != nil {
		return MemberResponse{}, memberNotFound(fmt.Errorf("change the role of member %d in workspace %d: %w", memberID, workspaceID, err))
	}
	target.Role = updated.Role
	return toMemberResponse(target), nil
}

// Remove takes a member out of the workspace. Only the owner may, and the
// owner cannot be removed, not even by themselves.
func (s *MemberService) Remove(ctx context.Context, userID, workspaceID, memberID int64) error {
	if _, err := s.access.Require(ctx, userID, workspaceID, PermManage); err != nil {
		return err
	}
	target, err := s.target(ctx, workspaceID, memberID)
	if err != nil {
		return err
	}
	if Role(target.Role) == RoleOwner {
		return response.BadRequest("The owner cannot be removed")
	}
	// Their chats stay in the database, out of their reach: see MemberService.
	if err := s.repo.DeleteMember(ctx, workspaceID, memberID); err != nil {
		return memberNotFound(fmt.Errorf("remove member %d from workspace %d: %w", memberID, workspaceID, err))
	}
	return nil
}

// Leave takes the user out of the workspace. Every member may leave but the
// owner, who can delete the workspace instead. After that the user is an
// outsider, who gets 404 for the workspace.
func (s *MemberService) Leave(ctx context.Context, userID, workspaceID int64) error {
	role, err := s.access.Require(ctx, userID, workspaceID, PermView)
	if err != nil {
		return err
	}
	if role == RoleOwner {
		return response.BadRequest("The owner cannot leave. Delete the workspace instead.")
	}
	// Their chats stay in the database, out of their reach: see MemberService.
	if err := s.repo.DeleteOwnMembership(ctx, workspaceID, userID); err != nil {
		return memberNotFound(fmt.Errorf("user %d leaves workspace %d: %w", userID, workspaceID, err))
	}
	return nil
}

// target finds the member that ChangeRole or Remove acts on. It looks in this
// workspace only, so the id of a member of another workspace is 404 too.
func (s *MemberService) target(ctx context.Context, workspaceID, memberID int64) (db.ListMembersRow, error) {
	m, err := s.repo.GetMember(ctx, workspaceID, memberID)
	if err != nil {
		return db.ListMembersRow{}, memberNotFound(fmt.Errorf("get member %d of workspace %d: %w", memberID, workspaceID, err))
	}
	return m, nil
}

// memberNotFound turns ErrMemberNotFound into the 404 "Member not found", and
// any other error as notFound does: a workspace the user cannot find into the
// 404 "Workspace not found", anything else, as it is, into a 500.
func memberNotFound(err error) error {
	if errors.Is(err, ErrMemberNotFound) {
		return response.NotFound("Member not found")
	}
	return notFound(err)
}
