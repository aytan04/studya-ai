package resourcegroup

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// The fake's people and rows. Workspace 100 has an owner, an editor and a
// member, the group 10 ("Week 1") and two resources. The outsider is not in
// it: they own workspace 200, with a group and a resource of its own. The
// owner also owns workspace 300, which is empty.
const (
	owner    int64 = 1
	editor   int64 = 2
	member   int64 = 3
	outsider int64 = 4

	workspaceID      int64 = 100
	otherWorkspaceID int64 = 200
	emptyWorkspaceID int64 = 300

	groupID      int64 = 10 // "Week 1", in workspace 100
	otherGroupID int64 = 20 // in workspace 200
	noGroupID    int64 = 99 // no group has this id

	resourceA     int64 = 1001 // in workspace 100
	resourceB     int64 = 1002 // in workspace 100
	otherResource int64 = 2001 // in workspace 200
	noResourceID  int64 = 9999 // no resource has this id
)

// fakeTime is when the fake's groups were made. It is not in UTC, so the tests
// see that the answers give times in UTC.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// fakeRepository is the Repository in memory. Like the SQL, its writes find
// the group only when the user may edit its workspace, and AddResource takes
// only resources of the group's workspace, each once. Every change moves
// updatedAt on by a minute.
type fakeRepository struct {
	roles     map[int64]map[int64]workspace.Role // workspace id → user id → role
	groups    map[int64]db.ResourceGroup
	resources map[int64]int64   // resource id → the workspace it is in
	items     map[int64][]int64 // group id → its resources' ids, smallest first
	nextID    int64
	// fail makes a method return an error instead of doing its work: the key
	// is the method's name.
	fail map[string]error
}

var _ Repository = (*fakeRepository)(nil)

func newFakeRepository() *fakeRepository {
	return &fakeRepository{
		roles: map[int64]map[int64]workspace.Role{
			workspaceID:      {owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
			otherWorkspaceID: {outsider: workspace.RoleOwner},
			emptyWorkspaceID: {owner: workspace.RoleOwner},
		},
		groups: map[int64]db.ResourceGroup{
			groupID:      {ID: groupID, WorkspaceID: workspaceID, Name: "Week 1", CreatedAt: fakeTime, UpdatedAt: fakeTime},
			otherGroupID: {ID: otherGroupID, WorkspaceID: otherWorkspaceID, Name: "Other", CreatedAt: fakeTime, UpdatedAt: fakeTime},
		},
		resources: map[int64]int64{resourceA: workspaceID, resourceB: workspaceID, otherResource: otherWorkspaceID},
		items:     map[int64][]int64{},
		nextID:    100,
		fail:      map[string]error{},
	}
}

// row is the group as the queries give it. ResourceIds is nil for a group
// without any, the worst a repository may answer: the service must still
// send [].
func (f *fakeRepository) row(g db.ResourceGroup) db.ListGroupsRow {
	return db.ListGroupsRow{
		ID: g.ID, WorkspaceID: g.WorkspaceID, Name: g.Name, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		ResourceIds: f.items[g.ID],
	}
}

// mayEdit is the SQL's check: the group is in the workspace, and the user is
// its owner or an editor.
func (f *fakeRepository) mayEdit(id, workspaceID, userID int64) bool {
	g, ok := f.groups[id]
	return ok && g.WorkspaceID == workspaceID && f.roles[workspaceID][userID].Can(workspace.PermEdit)
}

// touch marks the group as changed.
func (f *fakeRepository) touch(id int64) {
	g := f.groups[id]
	g.UpdatedAt = g.UpdatedAt.Add(time.Minute)
	f.groups[id] = g
}

func (f *fakeRepository) GetMembership(_ context.Context, workspaceID, userID int64) (workspace.Role, error) {
	if err := f.fail["GetMembership"]; err != nil {
		return "", err
	}
	role, ok := f.roles[workspaceID][userID]
	if !ok {
		return "", workspace.ErrNotMember
	}
	return role, nil
}

func (f *fakeRepository) Create(_ context.Context, workspaceID int64, name string) (db.ResourceGroup, error) {
	if err := f.fail["Create"]; err != nil {
		return db.ResourceGroup{}, err
	}
	f.nextID++
	made := fakeTime.Add(time.Duration(f.nextID) * time.Second)
	g := db.ResourceGroup{ID: f.nextID, WorkspaceID: workspaceID, Name: name, CreatedAt: made, UpdatedAt: made}
	f.groups[g.ID] = g
	return g, nil
}

// List gives the groups oldest first, as the SQL does, and nil for none.
func (f *fakeRepository) List(_ context.Context, workspaceID int64) ([]db.ListGroupsRow, error) {
	if err := f.fail["List"]; err != nil {
		return nil, err
	}
	var rows []db.ListGroupsRow
	for _, g := range f.groups {
		if g.WorkspaceID == workspaceID {
			rows = append(rows, f.row(g))
		}
	}
	slices.SortFunc(rows, func(a, b db.ListGroupsRow) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return rows, nil
}

func (f *fakeRepository) GetForUser(_ context.Context, id, userID int64) (db.GetGroupForUserRow, error) {
	if err := f.fail["GetForUser"]; err != nil {
		return db.GetGroupForUserRow{}, err
	}
	g, ok := f.groups[id]
	role, isMember := f.roles[g.WorkspaceID][userID]
	if !ok || !isMember {
		return db.GetGroupForUserRow{}, ErrNotFound
	}
	return db.GetGroupForUserRow{ID: id, WorkspaceID: g.WorkspaceID, Role: string(role)}, nil
}

func (f *fakeRepository) Get(_ context.Context, id int64) (db.ListGroupsRow, error) {
	if err := f.fail["Get"]; err != nil {
		return db.ListGroupsRow{}, err
	}
	g, ok := f.groups[id]
	if !ok {
		return db.ListGroupsRow{}, ErrNotFound
	}
	return f.row(g), nil
}

func (f *fakeRepository) Rename(_ context.Context, id, workspaceID, userID int64, name string) error {
	if err := f.fail["Rename"]; err != nil {
		return err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return ErrNotFound
	}
	g := f.groups[id]
	g.Name = name
	f.groups[id] = g
	f.touch(id)
	return nil
}

// Delete deletes the group and its items, as the CASCADE does; the resources
// stay.
func (f *fakeRepository) Delete(_ context.Context, id, workspaceID, userID int64) error {
	if err := f.fail["Delete"]; err != nil {
		return err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return ErrNotFound
	}
	delete(f.groups, id)
	delete(f.items, id)
	return nil
}

func (f *fakeRepository) AddResource(_ context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error) {
	if err := f.fail["AddResource"]; err != nil {
		return db.ListGroupsRow{}, err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return db.ListGroupsRow{}, ErrNotFound
	}
	if ws, ok := f.resources[resourceID]; !ok || ws != workspaceID {
		return db.ListGroupsRow{}, ErrResourceNotFound
	}
	if !slices.Contains(f.items[id], resourceID) {
		f.items[id] = slices.Sorted(slices.Values(append(f.items[id], resourceID)))
		f.touch(id)
	}
	return f.row(f.groups[id]), nil
}

func (f *fakeRepository) RemoveResource(_ context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error) {
	if err := f.fail["RemoveResource"]; err != nil {
		return db.ListGroupsRow{}, err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return db.ListGroupsRow{}, ErrNotFound
	}
	if i := slices.Index(f.items[id], resourceID); i >= 0 {
		f.items[id] = slices.Delete(f.items[id], i, i+1)
		f.touch(id)
	}
	return f.row(f.groups[id]), nil
}

// wantAppError fails the test unless err is an AppError with status and
// message.
func wantAppError(t *testing.T, label string, err error, status int, message string) {
	t.Helper()
	var appErr *response.AppError
	if !errors.As(err, &appErr) || appErr.Status != status || appErr.Message != message {
		t.Errorf("%s: got %v, want %d %q", label, err, status, message)
	}
}

// Create trims the name and stores the group in the workspace. The answer is
// in UTC, and has no resources: [], not null.
func TestCreate(t *testing.T) {
	repo := newFakeRepository()
	got, err := NewService(repo).Create(context.Background(), editor, workspaceID, "  Week 2 \t")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Week 2" || got.WorkspaceID != workspaceID || got.ResourceIDs == nil || len(got.ResourceIDs) != 0 ||
		got.CreatedAt.Location() != time.UTC || got.UpdatedAt.Location() != time.UTC {
		t.Errorf("got %+v, want Week 2 in workspace 100, with resourceIds [], in UTC", got)
	}
	if stored := repo.groups[got.ID]; stored.Name != "Week 2" || stored.WorkspaceID != workspaceID {
		t.Errorf("stored %+v, want Week 2 in workspace 100", stored)
	}
}

// The name is trimmed, and must hold 1 to 100 characters, for Create and
// Rename alike. Access comes first: an outsider gets 404 even with a bad name.
func TestNameRules(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(svc *Service, userID int64, name string) error{
		"Create": func(svc *Service, userID int64, name string) error {
			_, err := svc.Create(ctx, userID, workspaceID, name)
			return err
		},
		"Rename": func(svc *Service, userID int64, name string) error {
			_, err := svc.Rename(ctx, userID, groupID, name)
			return err
		},
	}
	for call, do := range calls {
		svc := NewService(newFakeRepository())
		for _, tt := range []struct {
			name, message string
		}{
			{"", "Name cannot be empty"},
			{" \t\n", "Name cannot be empty"},
			{strings.Repeat("a", maxNameLength+1), "Name must be at most 100 characters"},
		} {
			wantAppError(t, call+" "+tt.message, do(svc, editor, tt.name), http.StatusBadRequest, tt.message)
		}
		if err := do(svc, editor, strings.Repeat("ə", maxNameLength)); err != nil {
			t.Errorf("%s with 100 letters of two bytes: %v, want nil", call, err)
		}
		notFound := map[string]string{"Create": "Workspace not found", "Rename": "Resource group not found"}[call]
		wantAppError(t, call+" by an outsider, with an empty name", do(svc, outsider, ""), http.StatusNotFound, notFound)
	}
}

// List gives the workspace's groups oldest first, none of another
// workspace's. With no groups, and for a group without resources, the lists
// are [], not nil.
func TestList(t *testing.T) {
	repo := newFakeRepository()
	svc := NewService(repo)
	ctx := context.Background()
	second, err := svc.Create(ctx, owner, workspaceID, "Week 2")
	if err != nil {
		t.Fatal(err)
	}

	list, err := svc.List(ctx, member, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, g := range list {
		ids = append(ids, g.ID)
		if g.ResourceIDs == nil {
			t.Errorf("group %d: resourceIds is nil, want []", g.ID)
		}
	}
	if !slices.Equal(ids, []int64{groupID, second.ID}) {
		t.Errorf("listed %v, want %v: oldest first, none of another workspace", ids, []int64{groupID, second.ID})
	}
	if empty, err := svc.List(ctx, owner, emptyWorkspaceID); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("a workspace without groups: got %#v, %v; want [], nil", empty, err)
	}
	_, err = svc.List(ctx, outsider, workspaceID)
	wantAppError(t, "an outsider", err, http.StatusNotFound, "Workspace not found")
}

// AddResource puts a resource in the group once, however often it is added,
// and keeps the ids smallest first. Only a change moves updatedAt on. A
// resource of another workspace, and one that does not exist, get the same
// 404 "Resource not found", and change nothing.
func TestAddResource(t *testing.T) {
	repo := newFakeRepository()
	svc := NewService(repo)
	ctx := context.Background()

	var last GroupResponse
	for _, step := range []struct {
		label    string
		resource int64
		want     []int64
		moves    bool // whether updatedAt moves on
	}{
		{"B", resourceB, []int64{resourceB}, true},
		{"A", resourceA, []int64{resourceA, resourceB}, true},
		{"A again", resourceA, []int64{resourceA, resourceB}, false},
	} {
		got, err := svc.AddResource(ctx, editor, groupID, step.resource)
		if err != nil || !slices.Equal(got.ResourceIDs, step.want) {
			t.Fatalf("%s: got %v, %v; want %v", step.label, got.ResourceIDs, err, step.want)
		}
		if moved := got.UpdatedAt.After(last.UpdatedAt); last.ID != 0 && moved != step.moves {
			t.Errorf("%s: updatedAt moved: %v, want %v", step.label, moved, step.moves)
		}
		last = got
	}

	for label, resource := range map[string]int64{"another workspace's": otherResource, "no such resource": noResourceID} {
		_, err := svc.AddResource(ctx, editor, groupID, resource)
		wantAppError(t, label, err, http.StatusNotFound, "Resource not found")
	}
	if got := repo.items[groupID]; !slices.Equal(got, []int64{resourceA, resourceB}) {
		t.Errorf("the group holds %v, want A and B alone", got)
	}
}

// RemoveResource takes a resource out of the group. One that is not in it,
// or does not exist at all, is fine: the answer is the group as it is.
func TestRemoveResource(t *testing.T) {
	repo := newFakeRepository()
	repo.items[groupID] = []int64{resourceA, resourceB}
	svc := NewService(repo)
	ctx := context.Background()

	for _, step := range []struct {
		label    string
		resource int64
		want     []int64
	}{
		{"A", resourceA, []int64{resourceB}},
		{"A again", resourceA, []int64{resourceB}},
		{"no such resource", noResourceID, []int64{resourceB}},
		{"B", resourceB, []int64{}},
	} {
		got, err := svc.RemoveResource(ctx, editor, groupID, step.resource)
		if err != nil || got.ResourceIDs == nil || !slices.Equal(got.ResourceIDs, step.want) {
			t.Errorf("%s: got %#v, %v; want %v", step.label, got.ResourceIDs, err, step.want)
		}
	}
}

// Deleting a group keeps its resources. The group is gone after, for its
// owner too.
func TestDeleteKeepsTheResources(t *testing.T) {
	repo := newFakeRepository()
	repo.items[groupID] = []int64{resourceA, resourceB}
	svc := NewService(repo)
	ctx := context.Background()

	wantAppError(t, "a member", svc.Delete(ctx, member, groupID), http.StatusForbidden, "You don't have permission to do this")
	if err := svc.Delete(ctx, editor, groupID); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.groups[groupID]; ok {
		t.Error("the group is still there")
	}
	if _, okA := repo.resources[resourceA]; !okA || len(repo.resources) != 3 {
		t.Errorf("the resources are %v, want all three left", repo.resources)
	}
	wantAppError(t, "deleted again", svc.Delete(ctx, owner, groupID), http.StatusNotFound, "Resource group not found")
}

// Every error of the repository becomes the right answer: its sentinels the
// 404 they stand for, anything else a 500 that keeps the cause.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	dbDown := errors.New("connection refused")
	calls := map[string]func(svc *Service) error{
		"Create": func(svc *Service) error {
			_, err := svc.Create(ctx, owner, workspaceID, "Week 2")
			return err
		},
		"List": func(svc *Service) error {
			_, err := svc.List(ctx, owner, workspaceID)
			return err
		},
		"Rename": func(svc *Service) error {
			_, err := svc.Rename(ctx, owner, groupID, "Week 2")
			return err
		},
		"Delete": func(svc *Service) error {
			return svc.Delete(ctx, owner, groupID)
		},
		"AddResource": func(svc *Service) error {
			_, err := svc.AddResource(ctx, owner, groupID, resourceA)
			return err
		},
		"RemoveResource": func(svc *Service) error {
			_, err := svc.RemoveResource(ctx, owner, groupID, resourceA)
			return err
		},
	}
	for _, tt := range []struct {
		call, fails string // the service method called, the repository method that fails
		err         error
		status      int
		message     string
	}{
		{"Create", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"List", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"Rename", "GetForUser", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"Delete", "GetForUser", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"AddResource", "GetForUser", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"RemoveResource", "GetForUser", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		// The SQL found nothing it may change: the group was deleted, or the
		// user lost the right, after GetForUser.
		{"Rename", "Rename", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"Rename", "Get", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"Delete", "Delete", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"AddResource", "AddResource", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"AddResource", "AddResource", ErrResourceNotFound, http.StatusNotFound, "Resource not found"},
		{"RemoveResource", "RemoveResource", ErrNotFound, http.StatusNotFound, "Resource group not found"},
		{"Create", "GetMembership", dbDown, http.StatusInternalServerError, ""},
		{"Create", "Create", dbDown, http.StatusInternalServerError, ""},
		{"List", "List", dbDown, http.StatusInternalServerError, ""},
		{"Rename", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Rename", "Rename", dbDown, http.StatusInternalServerError, ""},
		{"Rename", "Get", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "Delete", dbDown, http.StatusInternalServerError, ""},
		{"AddResource", "AddResource", dbDown, http.StatusInternalServerError, ""},
		{"RemoveResource", "RemoveResource", dbDown, http.StatusInternalServerError, ""},
	} {
		label := tt.call + ", when " + tt.fails + " fails with " + tt.err.Error()
		repo := newFakeRepository()
		repo.fail[tt.fails] = tt.err
		err := calls[tt.call](NewService(repo))
		if tt.status != http.StatusInternalServerError {
			wantAppError(t, label, err, tt.status, tt.message)
			continue
		}
		if got := response.FromError(err); got.Status != http.StatusInternalServerError || !errors.Is(err, dbDown) {
			t.Errorf("%s: got %v (%d), want a 500 that keeps the cause", label, err, got.Status)
		}
	}
}
