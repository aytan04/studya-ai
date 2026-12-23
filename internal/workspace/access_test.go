package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/aytan04/studya/internal/response"
)

// membership is a user in a workspace: how the fakes key their roles.
type membership struct{ workspaceID, userID int64 }

// fakeMemberships answers GetMembership from a map, as the repository does:
// ErrNotMember for a user who is not a member.
type fakeMemberships map[membership]Role

func (f fakeMemberships) GetMembership(_ context.Context, workspaceID, userID int64) (Role, error) {
	role, ok := f[membership{workspaceID, userID}]
	if !ok {
		return "", ErrNotMember
	}
	return role, nil
}

// failingMemberships fails every lookup with err.
type failingMemberships struct{ err error }

func (f failingMemberships) GetMembership(context.Context, int64, int64) (Role, error) {
	return "", f.err
}

var permissionNames = map[Permission]string{PermView: "PermView", PermEdit: "PermEdit", PermManage: "PermManage"}

// Who may do what, cell by cell: every role × every permission, then roles
// Can does not know, which may do nothing.
func TestRoleCan(t *testing.T) {
	tests := []struct {
		role Role
		perm Permission
		want bool
	}{
		{RoleOwner, PermView, true},
		{RoleOwner, PermEdit, true},
		{RoleOwner, PermManage, true},
		{RoleEditor, PermView, true},
		{RoleEditor, PermEdit, true},
		{RoleEditor, PermManage, false},
		{RoleMember, PermView, true},
		{RoleMember, PermEdit, false},
		{RoleMember, PermManage, false},

		{"admin", PermView, false},
		{"admin", PermEdit, false},
		{"admin", PermManage, false},
		{"", PermView, false},
		{"Owner", PermView, false}, // lower case only, as the CHECK in SQL has it
	}
	for _, tt := range tests {
		if got := tt.role.Can(tt.perm); got != tt.want {
			t.Errorf("Role(%q).Can(%s) = %v, want %v", tt.role, permissionNames[tt.perm], got, tt.want)
		}
	}
}

// No role may do a Permission that is none of the three, the zero one, left
// unset, included.
func TestRoleCanRefusesUnknownPermissions(t *testing.T) {
	for _, role := range []Role{RoleOwner, RoleEditor, RoleMember} {
		for _, p := range []Permission{0, PermManage + 1} {
			if role.Can(p) {
				t.Errorf("Role(%q).Can(Permission(%d)) = true, want false", role, p)
			}
		}
	}
}

// User ids and workspace ids are far apart, so a Require that swapped them
// would find no membership and fail the allowed cases.
const (
	workspaceID      int64 = 100
	otherWorkspaceID int64 = 200

	owner       int64 = 1
	editor      int64 = 2
	member      int64 = 3
	outsider    int64 = 4 // owns otherWorkspaceID, is not in workspaceID
	unknownRole int64 = 5 // has a role this code does not know
)

func TestRequire(t *testing.T) {
	access := NewAccess(fakeMemberships{
		{workspaceID, owner}:         RoleOwner,
		{workspaceID, editor}:        RoleEditor,
		{workspaceID, member}:        RoleMember,
		{workspaceID, unknownRole}:   "viewer",
		{otherWorkspaceID, outsider}: RoleOwner,
	})
	messages := map[int]string{
		http.StatusNotFound:  "Workspace not found",
		http.StatusForbidden: "You don't have permission to do this",
	}
	tests := []struct {
		name        string
		userID      int64
		workspaceID int64
		perm        Permission
		wantRole    Role
		wantStatus  int // 0: allowed
	}{
		{"owner manages", owner, workspaceID, PermManage, RoleOwner, 0},
		{"editor edits", editor, workspaceID, PermEdit, RoleEditor, 0},
		{"member views", member, workspaceID, PermView, RoleMember, 0},
		{"editor cannot manage", editor, workspaceID, PermManage, "", http.StatusForbidden},
		{"member cannot edit", member, workspaceID, PermEdit, "", http.StatusForbidden},
		{"member cannot manage", member, workspaceID, PermManage, "", http.StatusForbidden},
		{"unknown role cannot even view", unknownRole, workspaceID, PermView, "", http.StatusForbidden},
		// An outsider gets 404 whatever they ask for, never 403, so a workspace
		// they are not in looks the same as one that does not exist.
		{"outsider views", outsider, workspaceID, PermView, "", http.StatusNotFound},
		{"outsider manages", outsider, workspaceID, PermManage, "", http.StatusNotFound},
		{"no such workspace", owner, 999, PermView, "", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			role, err := access.Require(context.Background(), tt.userID, tt.workspaceID, tt.perm)
			if tt.wantStatus == 0 {
				if err != nil || role != tt.wantRole {
					t.Fatalf("got %q, %v; want %q, nil", role, err, tt.wantRole)
				}
				return
			}
			if err == nil {
				t.Fatalf("got role %q and no error, want %d", role, tt.wantStatus)
			}
			if got := response.FromError(err); got.Status != tt.wantStatus || got.Message != messages[tt.wantStatus] {
				t.Errorf("got %d %q, want %d %q", got.Status, got.Message, tt.wantStatus, messages[tt.wantStatus])
			}
			if role != "" {
				t.Errorf("got role %q with the error, want none", role)
			}
		})
	}
}

// CheckRole lets through exactly what Role.Can allows, and answers everything
// else with Require's 403, for a role it does not know too.
func TestCheckRole(t *testing.T) {
	for _, role := range []Role{RoleOwner, RoleEditor, RoleMember, "viewer", ""} {
		for _, p := range []Permission{PermView, PermEdit, PermManage, 0} {
			err := CheckRole(role, p)
			if role.Can(p) {
				if err != nil {
					t.Errorf("CheckRole(%q, %d) = %v, want nil", role, p, err)
				}
				continue
			}
			if got := response.FromError(err); err == nil || got.Status != http.StatusForbidden || got.Message != "You don't have permission to do this" {
				t.Errorf("CheckRole(%q, %d) = %v, want 403", role, p, err)
			}
		}
	}
}

// Either sentinel error, even wrapped, is the 404. A database error is not a
// missing membership: it stays an error of its own, which the client gets as
// a 500, not as a 404.
func TestRequireReaderErrors(t *testing.T) {
	down := errors.New("connection refused")
	for _, c := range []struct {
		err  error
		want int
	}{
		{ErrNotMember, http.StatusNotFound},
		{ErrNotFound, http.StatusNotFound},
		{fmt.Errorf("lookup: %w", ErrNotMember), http.StatusNotFound},
		{down, http.StatusInternalServerError},
	} {
		_, err := NewAccess(failingMemberships{c.err}).Require(context.Background(), owner, workspaceID, PermView)
		if got := response.FromError(err).Status; err == nil || got != c.want {
			t.Errorf("reader error %v: got %v (%d), want %d", c.err, err, got, c.want)
		}
		if c.want == http.StatusInternalServerError && !errors.Is(err, down) {
			t.Errorf("got %v, want it to wrap %v", err, down)
		}
	}
}
