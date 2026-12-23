package workspace

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/aytan04/studya/internal/db"
)

// The member ids (workspace_members.id) of the fake's rows. They are far from
// the user ids and the workspace ids, so a service that mixed a member id up
// with another id would find no one.
const (
	ownerRow    int64 = 1001 // owner, in workspaceID
	editorRow   int64 = 1002 // editor, in workspaceID
	memberRow   int64 = 1003 // member, in workspaceID
	outsiderRow int64 = 2001 // outsider, the owner of otherWorkspaceID
)

const msgMemberNotFound = "Member not found"

// fakeMember is a workspace_members row, with its user's name and email.
type fakeMember struct {
	workspaceID int64
	row         db.ListMembersRow
}

// fakeMemberRepository keeps member rows in a map by member id, and answers
// like the real repository: its writes refuse what the SQL refuses, and give
// ErrMemberNotFound (ErrNotMember for DeleteOwnMembership) when they find
// nothing to change. A method named in fail returns that error instead. calls
// records the writes it was asked to do, in order.
type fakeMemberRepository struct {
	members map[int64]fakeMember
	fail    map[string]error
	calls   []string
}

var _ MemberRepository = (*fakeMemberRepository)(nil)

// newFakeMemberRepository holds the same people as newFakeRepository:
// workspaceID with owner, editor and member in it, and otherWorkspaceID, owned
// by outsider.
func newFakeMemberRepository() *fakeMemberRepository {
	f := &fakeMemberRepository{members: map[int64]fakeMember{}}
	f.add(ownerRow, workspaceID, owner, RoleOwner, "Owner")
	f.add(editorRow, workspaceID, editor, RoleEditor, "Editor")
	f.add(memberRow, workspaceID, member, RoleMember, "Member")
	f.add(outsiderRow, otherWorkspaceID, outsider, RoleOwner, "Outsider")
	return f
}

func (f *fakeMemberRepository) add(id, workspaceID, userID int64, role Role, name string) {
	f.members[id] = fakeMember{workspaceID, db.ListMembersRow{
		ID: id, UserID: userID, Name: name, Email: name + "@example.com", Role: string(role), JoinedAt: fakeTime,
	}}
}

// roleOf is the role in the member row, or "" when the row is gone.
func (f *fakeMemberRepository) roleOf(memberID int64) Role {
	return Role(f.members[memberID].row.Role)
}

func (f *fakeMemberRepository) GetMembership(_ context.Context, workspaceID, userID int64) (Role, error) {
	if err := f.fail["GetMembership"]; err != nil {
		return "", err
	}
	for _, m := range f.members {
		if m.workspaceID == workspaceID && m.row.UserID == userID {
			return Role(m.row.Role), nil
		}
	}
	return "", ErrNotMember
}

// ListMembers answers in member id order. The real one sorts in SQL, which
// members_queries_test.go checks.
func (f *fakeMemberRepository) ListMembers(_ context.Context, workspaceID int64) ([]db.ListMembersRow, error) {
	if err := f.fail["ListMembers"]; err != nil {
		return nil, err
	}
	var rows []db.ListMembersRow
	for _, id := range slices.Sorted(maps.Keys(f.members)) {
		if m := f.members[id]; m.workspaceID == workspaceID {
			rows = append(rows, m.row)
		}
	}
	return rows, nil
}

func (f *fakeMemberRepository) GetMember(_ context.Context, workspaceID, memberID int64) (db.ListMembersRow, error) {
	if err := f.fail["GetMember"]; err != nil {
		return db.ListMembersRow{}, err
	}
	m, ok := f.members[memberID]
	if !ok || m.workspaceID != workspaceID {
		return db.ListMembersRow{}, ErrMemberNotFound
	}
	return m.row, nil
}

// UpdateMemberRole refuses the owner's row, and owner as the new role, as the
// SQL does.
func (f *fakeMemberRepository) UpdateMemberRole(_ context.Context, workspaceID, memberID int64, role Role) (db.WorkspaceMember, error) {
	f.calls = append(f.calls, "UpdateMemberRole")
	if err := f.fail["UpdateMemberRole"]; err != nil {
		return db.WorkspaceMember{}, err
	}
	m, ok := f.members[memberID]
	if !ok || m.workspaceID != workspaceID || Role(m.row.Role) == RoleOwner || (role != RoleEditor && role != RoleMember) {
		return db.WorkspaceMember{}, ErrMemberNotFound
	}
	m.row.Role = string(role)
	f.members[memberID] = m
	return db.WorkspaceMember{ID: memberID, WorkspaceID: workspaceID, UserID: m.row.UserID, Role: m.row.Role, JoinedAt: m.row.JoinedAt}, nil
}

// DeleteMember refuses the owner's row, as the SQL does.
func (f *fakeMemberRepository) DeleteMember(_ context.Context, workspaceID, memberID int64) error {
	f.calls = append(f.calls, "DeleteMember")
	if err := f.fail["DeleteMember"]; err != nil {
		return err
	}
	m, ok := f.members[memberID]
	if !ok || m.workspaceID != workspaceID || Role(m.row.Role) == RoleOwner {
		return ErrMemberNotFound
	}
	delete(f.members, memberID)
	return nil
}

// DeleteOwnMembership refuses the owner, as the SQL does.
func (f *fakeMemberRepository) DeleteOwnMembership(_ context.Context, workspaceID, userID int64) error {
	f.calls = append(f.calls, "DeleteOwnMembership")
	if err := f.fail["DeleteOwnMembership"]; err != nil {
		return err
	}
	for id, m := range f.members {
		if m.workspaceID == workspaceID && m.row.UserID == userID && Role(m.row.Role) != RoleOwner {
			delete(f.members, id)
			return nil
		}
	}
	return ErrNotMember
}

// Any member may list the members, and gets each with the agreed fields and
// joinedAt in UTC. An outsider gets 404, as for a workspace that does not
// exist.
func TestListMembers(t *testing.T) {
	s := NewMemberService(newFakeMemberRepository())
	ctx := context.Background()

	got, err := s.List(ctx, member, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"memberId":1001,"userId":1,"name":"Owner","email":"Owner@example.com","role":"owner","joinedAt":"2026-12-01T05:00:00Z"},` +
		`{"memberId":1002,"userId":2,"name":"Editor","email":"Editor@example.com","role":"editor","joinedAt":"2026-12-01T05:00:00Z"},` +
		`{"memberId":1003,"userId":3,"name":"Member","email":"Member@example.com","role":"member","joinedAt":"2026-12-01T05:00:00Z"}]`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}

	_, err = s.List(ctx, outsider, workspaceID)
	wantError(t, "outsider", err, http.StatusNotFound, msgNotFound)
	_, err = s.List(ctx, owner, 999)
	wantError(t, "no such workspace", err, http.StatusNotFound, msgNotFound)
}

// Only the owner may change a role, to editor or member, and never their own.
// Require comes first, so an outsider gets 404 even for the role owner. Every
// refusal comes before any write.
func TestChangeRole(t *testing.T) {
	repo := newFakeMemberRepository()
	s := NewMemberService(repo)
	ctx := context.Background()

	for _, c := range []struct {
		label    string
		userID   int64
		memberID int64
		role     Role
		status   int
		message  string
	}{
		{"editor", editor, memberRow, RoleEditor, http.StatusForbidden, msgForbidden},
		{"member", member, editorRow, RoleMember, http.StatusForbidden, msgForbidden},
		{"outsider", outsider, memberRow, RoleEditor, http.StatusNotFound, msgNotFound},
		{"outsider, role owner", outsider, memberRow, RoleOwner, http.StatusNotFound, msgNotFound},
		{"role owner", owner, memberRow, RoleOwner, http.StatusBadRequest, "Role must be editor or member"},
		{"unknown role", owner, memberRow, "admin", http.StatusBadRequest, "Role must be editor or member"},
		{"no role", owner, memberRow, "", http.StatusBadRequest, "Role must be editor or member"},
		{"the owner's own row", owner, ownerRow, RoleEditor, http.StatusBadRequest, "The owner's role cannot be changed"},
		{"a member of another workspace", owner, outsiderRow, RoleEditor, http.StatusNotFound, msgMemberNotFound},
		{"no such member", owner, 9999, RoleEditor, http.StatusNotFound, msgMemberNotFound},
	} {
		_, err := s.ChangeRole(ctx, c.userID, workspaceID, c.memberID, c.role)
		wantError(t, c.label, err, c.status, c.message)
	}
	if len(repo.calls) != 0 {
		t.Fatalf("refused changes still wrote: %v", repo.calls)
	}

	got, err := s.ChangeRole(ctx, owner, workspaceID, memberRow, RoleEditor)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"memberId":1003,"userId":3,"name":"Member","email":"Member@example.com","role":"editor","joinedAt":"2026-12-01T05:00:00Z"}`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if _, err := s.ChangeRole(ctx, owner, workspaceID, editorRow, RoleMember); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]Role{ownerRow: RoleOwner, editorRow: RoleMember, memberRow: RoleEditor, outsiderRow: RoleOwner} {
		if got := repo.roleOf(id); got != want {
			t.Errorf("member %d: role %q, want %q", id, got, want)
		}
	}
}

// Only the owner may remove a member, and never themselves. Every refusal
// comes before any write. The removed user is an outsider afterwards.
func TestRemove(t *testing.T) {
	repo := newFakeMemberRepository()
	s := NewMemberService(repo)
	ctx := context.Background()

	for _, c := range []struct {
		label    string
		userID   int64
		memberID int64
		status   int
		message  string
	}{
		{"editor", editor, memberRow, http.StatusForbidden, msgForbidden},
		{"member", member, editorRow, http.StatusForbidden, msgForbidden},
		{"member, their own row", member, memberRow, http.StatusForbidden, msgForbidden},
		{"outsider", outsider, memberRow, http.StatusNotFound, msgNotFound},
		{"the owner's own row", owner, ownerRow, http.StatusBadRequest, "The owner cannot be removed"},
		{"a member of another workspace", owner, outsiderRow, http.StatusNotFound, msgMemberNotFound},
		{"no such member", owner, 9999, http.StatusNotFound, msgMemberNotFound},
	} {
		wantError(t, c.label, s.Remove(ctx, c.userID, workspaceID, c.memberID), c.status, c.message)
	}
	if len(repo.calls) != 0 || len(repo.members) != 4 {
		t.Fatalf("refused removals still wrote: %v", repo.calls)
	}

	if err := s.Remove(ctx, owner, workspaceID, memberRow); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.members[memberRow]; ok {
		t.Error("the member is still in the workspace")
	}
	_, err := s.List(ctx, member, workspaceID)
	wantError(t, "the removed user lists the members", err, http.StatusNotFound, msgNotFound)
	wantError(t, "removing them again", s.Remove(ctx, owner, workspaceID, memberRow), http.StatusNotFound, msgMemberNotFound)
}

// Every member but the owner may leave, and is an outsider afterwards.
func TestLeave(t *testing.T) {
	repo := newFakeMemberRepository()
	s := NewMemberService(repo)
	ctx := context.Background()

	wantError(t, "owner", s.Leave(ctx, owner, workspaceID), http.StatusBadRequest, "The owner cannot leave. Delete the workspace instead.")
	wantError(t, "outsider", s.Leave(ctx, outsider, workspaceID), http.StatusNotFound, msgNotFound)
	if len(repo.calls) != 0 {
		t.Fatalf("refused leaves still wrote: %v", repo.calls)
	}

	for _, userID := range []int64{member, editor} {
		if err := s.Leave(ctx, userID, workspaceID); err != nil {
			t.Fatalf("user %d leaves: %v", userID, err)
		}
		_, err := s.List(ctx, userID, workspaceID)
		wantError(t, "listing the members after leaving", err, http.StatusNotFound, msgNotFound)
		wantError(t, "leaving again", s.Leave(ctx, userID, workspaceID), http.StatusNotFound, msgNotFound)
	}
	if len(repo.members) != 2 || repo.roleOf(ownerRow) != RoleOwner {
		t.Errorf("got members %+v, want the two owners only", repo.members)
	}
}

// Whatever a repository method answers after Require has let the user in, the
// service maps it: ErrMemberNotFound to the member's 404, as when the member
// is removed in the meantime; ErrNotMember and ErrNotFound to the workspace's
// 404, as when the user is removed in the meantime; and any other error to a
// 500 that wraps it.
func TestMemberServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	down := errors.New("connection reset")
	for _, c := range []struct {
		label  string
		method string // the repository method that fails
		call   func(s *MemberService) error
	}{
		{"List", "ListMembers", func(s *MemberService) error { _, err := s.List(ctx, owner, workspaceID); return err }},
		{"ChangeRole", "GetMember", func(s *MemberService) error {
			_, err := s.ChangeRole(ctx, owner, workspaceID, memberRow, RoleEditor)
			return err
		}},
		{"ChangeRole", "UpdateMemberRole", func(s *MemberService) error {
			_, err := s.ChangeRole(ctx, owner, workspaceID, memberRow, RoleEditor)
			return err
		}},
		{"Remove", "GetMember", func(s *MemberService) error { return s.Remove(ctx, owner, workspaceID, memberRow) }},
		{"Remove", "DeleteMember", func(s *MemberService) error { return s.Remove(ctx, owner, workspaceID, memberRow) }},
		{"Leave", "DeleteOwnMembership", func(s *MemberService) error { return s.Leave(ctx, member, workspaceID) }},
	} {
		for _, repoErr := range []error{ErrMemberNotFound, ErrNotMember, ErrNotFound, down} {
			repo := newFakeMemberRepository()
			repo.fail = map[string]error{c.method: repoErr}
			err := c.call(NewMemberService(repo))
			label := c.label + ", " + c.method + " fails with " + repoErr.Error()
			switch repoErr {
			case ErrMemberNotFound:
				wantError(t, label, err, http.StatusNotFound, msgMemberNotFound)
			case down:
				if !errors.Is(err, down) {
					t.Errorf("%s: got %v, want it to wrap %v", label, err, down)
				}
				wantError(t, label, err, http.StatusInternalServerError, "Internal server error")
			default:
				wantError(t, label, err, http.StatusNotFound, msgNotFound)
			}
		}
	}
}
