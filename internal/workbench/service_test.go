package workbench

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
// member, workbench 10, and two resources. The outsider is not in it: they
// own workspace 200, with workbench 20 and a resource of its own. The owner
// also owns workspace 300, which is empty.
const (
	owner    int64 = 1
	editor   int64 = 2
	member   int64 = 3
	outsider int64 = 4

	workspaceID      int64 = 100
	otherWorkspaceID int64 = 200
	emptyWorkspaceID int64 = 300

	workbenchID      int64 = 10 // "Cells", in workspace 100
	otherWorkbenchID int64 = 20 // in workspace 200
	noWorkbenchID    int64 = 99 // no workbench has this id

	resourceA     int64 = 1001 // "a.pdf", in workspace 100
	resourceB     int64 = 1002 // "b.pdf", in workspace 100
	otherResource int64 = 2001 // in workspace 200
)

// fakeTime is the fake's clock. It is not in UTC, so the tests see that the
// answers give times in UTC.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// fakeResource is a resource of the fake, with the workspace it is in.
type fakeResource struct {
	workspaceID int64
	row         db.ListWorkbenchResourcesRow
}

// fakeRepository is the Repository in memory. Like the SQL, its writes find
// the workbench only when the user may edit it, and SetResources links only
// resources of the workbench's workspace, each once.
type fakeRepository struct {
	roles       map[int64]map[int64]workspace.Role // workspace id → user id → role
	workbenches map[int64]db.Workbench
	resources   map[int64]fakeResource
	links       map[int64][]int64 // workbench id → the ids of its linked resources
	nextID      int64
	// fail makes a method return an error instead of doing its work: the key
	// is the method's name.
	fail map[string]error
	// setCalls are the ids each SetResources call got.
	setCalls [][]int64
}

var _ Repository = (*fakeRepository)(nil)

func newFakeRepository() *fakeRepository {
	f := &fakeRepository{
		roles: map[int64]map[int64]workspace.Role{
			workspaceID:      {owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
			otherWorkspaceID: {outsider: workspace.RoleOwner},
			emptyWorkspaceID: {owner: workspace.RoleOwner},
		},
		workbenches: map[int64]db.Workbench{},
		resources:   map[int64]fakeResource{},
		links:       map[int64][]int64{},
		nextID:      30,
		fail:        map[string]error{},
	}
	f.addWorkbench(workbenchID, workspaceID, "Cells")
	f.addWorkbench(otherWorkbenchID, otherWorkspaceID, "Atoms")
	f.addResource(resourceA, workspaceID, "a.pdf")
	f.addResource(resourceB, workspaceID, "b.pdf")
	f.addResource(otherResource, otherWorkspaceID, "other.pdf")
	return f
}

func (f *fakeRepository) addWorkbench(id, workspaceID int64, name string) {
	createdBy := owner
	f.workbenches[id] = db.Workbench{ID: id, WorkspaceID: workspaceID, Name: name, CreatedByID: &createdBy, CreatedAt: fakeTime, UpdatedAt: fakeTime}
}

func (f *fakeRepository) addResource(id, workspaceID int64, name string) {
	f.resources[id] = fakeResource{workspaceID, db.ListWorkbenchResourcesRow{
		ID: id, OriginalName: name, MimeType: "application/pdf", SizeBytes: 1024, ExtractionStatus: "done", CreatedAt: fakeTime,
	}}
}

// row is the workbench as ListWorkbenches returns it.
func (f *fakeRepository) row(w db.Workbench) db.ListWorkbenchesRow {
	return db.ListWorkbenchesRow{
		ID: w.ID, WorkspaceID: w.WorkspaceID, Name: w.Name, CreatedByID: w.CreatedByID,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, ResourceCount: int64(len(f.links[w.ID])),
	}
}

// mayEdit is the check of the SQL that changes a workbench: it is in that
// workspace, and the user is its owner or an editor there.
func (f *fakeRepository) mayEdit(id, workspaceID, userID int64) bool {
	w, ok := f.workbenches[id]
	role := f.roles[workspaceID][userID]
	return ok && w.WorkspaceID == workspaceID && (role == workspace.RoleOwner || role == workspace.RoleEditor)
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

func (f *fakeRepository) Create(_ context.Context, workspaceID, userID int64, name string) (db.Workbench, error) {
	if err := f.fail["Create"]; err != nil {
		return db.Workbench{}, err
	}
	f.nextID++
	w := db.Workbench{ID: f.nextID, WorkspaceID: workspaceID, Name: name, CreatedByID: &userID, CreatedAt: fakeTime, UpdatedAt: fakeTime}
	f.workbenches[w.ID] = w
	return w, nil
}

// List answers the newest id first, as its clock never moves. With no
// workbench it answers nil, as sqlc does.
func (f *fakeRepository) List(_ context.Context, workspaceID int64) ([]db.ListWorkbenchesRow, error) {
	if err := f.fail["List"]; err != nil {
		return nil, err
	}
	var rows []db.ListWorkbenchesRow
	for _, w := range f.workbenches {
		if w.WorkspaceID == workspaceID {
			rows = append(rows, f.row(w))
		}
	}
	slices.SortFunc(rows, func(a, b db.ListWorkbenchesRow) int { return cmp.Compare(b.ID, a.ID) })
	return rows, nil
}

func (f *fakeRepository) GetForUser(_ context.Context, id, userID int64) (db.GetWorkbenchForUserRow, error) {
	if err := f.fail["GetForUser"]; err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	w, ok := f.workbenches[id]
	role, isMember := f.roles[w.WorkspaceID][userID]
	if !ok || !isMember {
		return db.GetWorkbenchForUserRow{}, ErrNotFound
	}
	return db.GetWorkbenchForUserRow{
		ID: w.ID, WorkspaceID: w.WorkspaceID, Name: w.Name, CreatedByID: w.CreatedByID,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt, Role: string(role),
	}, nil
}

func (f *fakeRepository) Rename(_ context.Context, id, workspaceID, userID int64, name string) (db.ListWorkbenchesRow, error) {
	if err := f.fail["Rename"]; err != nil {
		return db.ListWorkbenchesRow{}, err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return db.ListWorkbenchesRow{}, ErrNotFound
	}
	w := f.workbenches[id]
	w.Name = name
	f.workbenches[id] = w
	return f.row(w), nil
}

func (f *fakeRepository) Delete(_ context.Context, id, workspaceID, userID int64) error {
	if err := f.fail["Delete"]; err != nil {
		return err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return ErrNotFound
	}
	delete(f.workbenches, id)
	delete(f.links, id)
	return nil
}

// ListResources answers by name, then id. With none it answers nil, as sqlc
// does.
func (f *fakeRepository) ListResources(_ context.Context, id int64) ([]db.ListWorkbenchResourcesRow, error) {
	if err := f.fail["ListResources"]; err != nil {
		return nil, err
	}
	var rows []db.ListWorkbenchResourcesRow
	for _, resourceID := range f.links[id] {
		rows = append(rows, f.resources[resourceID].row)
	}
	slices.SortFunc(rows, func(a, b db.ListWorkbenchResourcesRow) int {
		return cmp.Or(cmp.Compare(a.OriginalName, b.OriginalName), cmp.Compare(a.ID, b.ID))
	})
	return rows, nil
}

// SetResources keeps the old links when an id is wrong or comes twice, as the
// real one's row count does.
func (f *fakeRepository) SetResources(ctx context.Context, id, workspaceID, userID int64, resourceIDs []int64) ([]db.ListWorkbenchResourcesRow, error) {
	f.setCalls = append(f.setCalls, slices.Clone(resourceIDs))
	if err := f.fail["SetResources"]; err != nil {
		return nil, err
	}
	if !f.mayEdit(id, workspaceID, userID) {
		return nil, ErrNotFound
	}
	var linked []int64
	for _, resourceID := range resourceIDs {
		if r, ok := f.resources[resourceID]; ok && r.workspaceID == workspaceID && !slices.Contains(linked, resourceID) {
			linked = append(linked, resourceID)
		}
	}
	if len(linked) != len(resourceIDs) {
		return nil, ErrInvalidResources
	}
	f.links[id] = linked
	return f.ListResources(ctx, id)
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

// Create trims the name, stores the user as the creator, and answers in UTC
// with no resources.
func TestCreate(t *testing.T) {
	repo := newFakeRepository()
	got, err := NewService(repo).Create(context.Background(), editor, workspaceID, "  Genetics \t")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Genetics" || got.WorkspaceID != workspaceID || got.CreatedByID == nil || *got.CreatedByID != editor ||
		got.ResourceCount != 0 || got.CreatedAt.Location() != time.UTC || !got.CreatedAt.Equal(fakeTime) {
		t.Errorf("got %+v, want Genetics in workspace %d, made by the editor, with no resources, in UTC", got, workspaceID)
	}
	if stored := repo.workbenches[got.ID]; stored.Name != "Genetics" {
		t.Errorf("stored %+v, want the trimmed name", stored)
	}
}

// Create and Rename trim the name, and refuse one that is empty once trimmed
// or longer than 100 characters. Characters count, not bytes: 100 times "é"
// is 200 bytes, and fits.
func TestNameRules(t *testing.T) {
	type nameFunc func(svc *Service, name string) (WorkbenchResponse, error)
	for label, call := range map[string]nameFunc{
		"create": func(svc *Service, name string) (WorkbenchResponse, error) {
			return svc.Create(context.Background(), owner, workspaceID, name)
		},
		"rename": func(svc *Service, name string) (WorkbenchResponse, error) {
			return svc.Rename(context.Background(), owner, workbenchID, name)
		},
	} {
		for _, tt := range []struct {
			name, want, message string // want "" means refused, with message
		}{
			{"\t Cells \n", "Cells", ""},
			{strings.Repeat("é", 100), strings.Repeat("é", 100), ""},
			{"   ", "", "Name cannot be empty"},
			{"", "", "Name cannot be empty"},
			{strings.Repeat("é", 101), "", "Name must be at most 100 characters"},
		} {
			got, err := call(NewService(newFakeRepository()), tt.name)
			if tt.message != "" {
				wantAppError(t, fmt.Sprintf("%s %q", label, tt.name), err, http.StatusBadRequest, tt.message)
				continue
			}
			if err != nil || got.Name != tt.want {
				t.Errorf("%s %q: got %q, %v; want %q", label, tt.name, got.Name, err, tt.want)
			}
		}
	}
}

// Access comes first: who may not do it learns nothing from a bad name or a
// long list. An outsider gets 404, a member 403, whatever else is wrong.
func TestAccessIsCheckedFirst(t *testing.T) {
	ctx := context.Background()
	many := make([]int64, maxResources+1)
	for i := range many {
		many[i] = int64(5000 + i)
	}
	for _, tt := range []struct {
		label   string
		call    func(svc *Service) error
		status  int
		message string
	}{
		{"an outsider creates with an empty name", func(svc *Service) error {
			_, err := svc.Create(ctx, outsider, workspaceID, " ")
			return err
		}, http.StatusNotFound, "Workspace not found"},
		{"a member creates with an empty name", func(svc *Service) error {
			_, err := svc.Create(ctx, member, workspaceID, " ")
			return err
		}, http.StatusForbidden, "You don't have permission to do this"},
		{"an outsider renames to an empty name", func(svc *Service) error {
			_, err := svc.Rename(ctx, outsider, workbenchID, " ")
			return err
		}, http.StatusNotFound, "Workbench not found"},
		{"a member renames to an empty name", func(svc *Service) error {
			_, err := svc.Rename(ctx, member, workbenchID, " ")
			return err
		}, http.StatusForbidden, "You don't have permission to do this"},
		{"an outsider sets 51 resources", func(svc *Service) error {
			_, err := svc.SetResources(ctx, outsider, workbenchID, many)
			return err
		}, http.StatusNotFound, "Workbench not found"},
		{"a member sets 51 resources", func(svc *Service) error {
			_, err := svc.SetResources(ctx, member, workbenchID, many)
			return err
		}, http.StatusForbidden, "You don't have permission to do this"},
	} {
		repo := newFakeRepository()
		wantAppError(t, tt.label, tt.call(NewService(repo)), tt.status, tt.message)
		if len(repo.workbenches) != 2 || repo.workbenches[workbenchID].Name != "Cells" || len(repo.setCalls) != 0 {
			t.Errorf("%s: something changed anyway", tt.label)
		}
	}
}

// A workspace without workbenches, and a workbench without resources, give
// empty lists, not nil ones: the client gets [], not null.
func TestEmptyListsAreNotNil(t *testing.T) {
	svc := NewService(newFakeRepository())
	list, err := svc.List(context.Background(), owner, emptyWorkspaceID)
	if err != nil || list == nil || len(list) != 0 {
		t.Errorf("List: got %#v, %v; want an empty list", list, err)
	}
	resources, err := svc.ListResources(context.Background(), member, workbenchID)
	if err != nil || resources == nil || len(resources) != 0 {
		t.Errorf("ListResources: got %#v, %v; want an empty list", resources, err)
	}
}

// SetResources passes each id once, in the order it first came, and answers
// with the new list by name. An empty list unlinks everything.
func TestSetResources(t *testing.T) {
	repo := newFakeRepository()
	svc := NewService(repo)
	ctx := context.Background()

	got, err := svc.SetResources(ctx, editor, workbenchID, []int64{resourceB, resourceA, resourceB, resourceA})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{resourceB, resourceA}; !slices.Equal(repo.setCalls[0], want) {
		t.Errorf("the repository got %v, want %v", repo.setCalls[0], want)
	}
	if len(got) != 2 || got[0].OriginalName != "a.pdf" || got[1].OriginalName != "b.pdf" || got[0].CreatedAt.Location() != time.UTC {
		t.Errorf("got %+v, want a.pdf and b.pdf, by name, in UTC", got)
	}

	got, err = svc.SetResources(ctx, editor, workbenchID, []int64{})
	if err != nil || got == nil || len(got) != 0 || len(repo.links[workbenchID]) != 0 {
		t.Errorf("an empty list: got %#v, %v, links %v; want no resources left", got, err, repo.links[workbenchID])
	}
}

// At most 50 different resources: 50 pass, and so do 60 ids that are 50
// different ones; 51 get 400, before the repository is asked.
func TestSetResourcesLimit(t *testing.T) {
	repo := newFakeRepository()
	svc := NewService(repo)
	var ids []int64
	for i := range maxResources + 1 {
		id := int64(5000 + i)
		repo.addResource(id, workspaceID, fmt.Sprintf("%02d.pdf", i))
		ids = append(ids, id)
	}
	fifty := ids[:maxResources]

	if got, err := svc.SetResources(context.Background(), owner, workbenchID, fifty); err != nil || len(got) != maxResources {
		t.Errorf("50 resources: got %d, %v; want all 50", len(got), err)
	}
	repeated := append(slices.Clone(fifty), fifty[:10]...)
	if got, err := svc.SetResources(context.Background(), owner, workbenchID, repeated); err != nil || len(got) != maxResources {
		t.Errorf("60 ids, 50 different: got %d, %v; want all 50", len(got), err)
	}
	calls := len(repo.setCalls)
	_, err := svc.SetResources(context.Background(), owner, workbenchID, ids)
	wantAppError(t, "51 resources", err, http.StatusBadRequest, "A workbench can have at most 50 resources")
	if len(repo.setCalls) != calls {
		t.Error("51 resources: the repository was asked anyway")
	}
}

// An id that does not exist and one of another workspace get the same 400,
// and the old list stays.
func TestSetResourcesRefusesOtherIDs(t *testing.T) {
	for label, wrong := range map[string]int64{"another workspace's": otherResource, "no such resource": 987654} {
		repo := newFakeRepository()
		repo.links[workbenchID] = []int64{resourceA}
		_, err := NewService(repo).SetResources(context.Background(), owner, workbenchID, []int64{resourceB, wrong})
		wantAppError(t, label, err, http.StatusBadRequest, "Some resources do not exist in this workspace")
		if !slices.Equal(repo.links[workbenchID], []int64{resourceA}) {
			t.Errorf("%s: links %v, want the old list", label, repo.links[workbenchID])
		}
	}
}

// Every error of the repository becomes the right answer: its sentinels the
// 404 or 400 they stand for, anything else a 500 that keeps the cause.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	dbDown := errors.New("connection refused")
	calls := map[string]func(svc *Service) error{
		"Create": func(svc *Service) error {
			_, err := svc.Create(ctx, owner, workspaceID, "Genetics")
			return err
		},
		"List": func(svc *Service) error {
			_, err := svc.List(ctx, owner, workspaceID)
			return err
		},
		"Rename": func(svc *Service) error {
			_, err := svc.Rename(ctx, owner, workbenchID, "Genetics")
			return err
		},
		"Delete": func(svc *Service) error {
			return svc.Delete(ctx, owner, workbenchID)
		},
		"ListResources": func(svc *Service) error {
			_, err := svc.ListResources(ctx, owner, workbenchID)
			return err
		},
		"SetResources": func(svc *Service) error {
			_, err := svc.SetResources(ctx, owner, workbenchID, []int64{resourceA})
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
		{"Rename", "GetForUser", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"Delete", "GetForUser", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"ListResources", "GetForUser", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"SetResources", "GetForUser", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		// The SQL found nothing it may change: the workbench was deleted, or the
		// user lost the right, after GetForUser.
		{"Rename", "Rename", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"Delete", "Delete", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"SetResources", "SetResources", ErrNotFound, http.StatusNotFound, "Workbench not found"},
		{"SetResources", "SetResources", ErrInvalidResources, http.StatusBadRequest, "Some resources do not exist in this workspace"},
		{"Create", "GetMembership", dbDown, http.StatusInternalServerError, ""},
		{"Create", "Create", dbDown, http.StatusInternalServerError, ""},
		{"List", "List", dbDown, http.StatusInternalServerError, ""},
		{"Rename", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Rename", "Rename", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "Delete", dbDown, http.StatusInternalServerError, ""},
		{"ListResources", "ListResources", dbDown, http.StatusInternalServerError, ""},
		{"SetResources", "SetResources", dbDown, http.StatusInternalServerError, ""},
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

// uniqueIDs keeps the first of each id, in order, and never returns nil.
func TestUniqueIDs(t *testing.T) {
	if got := uniqueIDs(nil); got == nil || len(got) != 0 {
		t.Errorf("uniqueIDs(nil) = %#v, want an empty list", got)
	}
	if got := uniqueIDs([]int64{3, 1, 3, 2, 1}); !slices.Equal(got, []int64{3, 1, 2}) {
		t.Errorf("uniqueIDs = %v, want [3 1 2]", got)
	}
}
