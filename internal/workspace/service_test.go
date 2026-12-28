package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
)

// fakeTime is when the fake's workspaces were made. It is not in UTC, so the
// tests see whether the service sends times in UTC: 05:00Z.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// fakeRepository keeps workspaces and their members in maps, and answers like
// the real repository: ErrNotMember for a user who is not in a workspace,
// ErrNotFound for a write that finds nothing the user may change. A method
// named in fail returns that error instead.
type fakeRepository struct {
	workspaces map[int64]db.Workspace
	roles      map[membership]Role
	counts     map[int64]db.GetWorkspaceCountsRow
	activity   map[int64][]db.ListRecentActivityRow
	fileKeys   map[int64][]string // workspace id → the storage keys of its files
	// storage key → that file's Gemini copy (GeminiFileName, GeminiExpiresAt)
	copies map[string]db.ListWorkspaceFileKeysRow
	fail   map[string]error
	lastID int64

	activityLimit int32 // what ListRecentActivity was last asked for
	countsUser    int64 // whose chats GetCounts was last asked to count
}

var _ Repository = (*fakeRepository)(nil)

// newFakeRepository holds workspaceID, owned by owner, with editor and member
// in it, and otherWorkspaceID, owned by outsider and with nothing in it.
func newFakeRepository() *fakeRepository {
	return &fakeRepository{
		workspaces: map[int64]db.Workspace{
			workspaceID:      {ID: workspaceID, Name: "Biology", OwnerID: owner, CreatedAt: fakeTime, UpdatedAt: fakeTime},
			otherWorkspaceID: {ID: otherWorkspaceID, Name: "Chemistry", OwnerID: outsider, CreatedAt: fakeTime, UpdatedAt: fakeTime},
		},
		roles: map[membership]Role{
			{workspaceID, owner}:         RoleOwner,
			{workspaceID, editor}:        RoleEditor,
			{workspaceID, member}:        RoleMember,
			{otherWorkspaceID, outsider}: RoleOwner,
		},
		counts:   map[int64]db.GetWorkspaceCountsRow{},
		activity: map[int64][]db.ListRecentActivityRow{},
		fileKeys: map[int64][]string{},
		lastID:   otherWorkspaceID,
	}
}

func (f *fakeRepository) GetMembership(_ context.Context, workspaceID, userID int64) (Role, error) {
	if err := f.fail["GetMembership"]; err != nil {
		return "", err
	}
	role, ok := f.roles[membership{workspaceID, userID}]
	if !ok {
		return "", ErrNotMember
	}
	return role, nil
}

func (f *fakeRepository) CreateWithOwner(_ context.Context, name string, ownerID int64) (db.Workspace, error) {
	if err := f.fail["CreateWithOwner"]; err != nil {
		return db.Workspace{}, err
	}
	f.lastID++
	ws := db.Workspace{ID: f.lastID, Name: name, OwnerID: ownerID, CreatedAt: fakeTime, UpdatedAt: fakeTime}
	f.workspaces[ws.ID] = ws
	f.roles[membership{ws.ID, ownerID}] = RoleOwner
	return ws, nil
}

// ListForUser answers nil for no workspaces, the worst a repository may
// answer: the service must still send [].
func (f *fakeRepository) ListForUser(_ context.Context, userID int64) ([]db.ListWorkspacesForUserRow, error) {
	if err := f.fail["ListForUser"]; err != nil {
		return nil, err
	}
	var rows []db.ListWorkspacesForUserRow
	for _, id := range slices.Sorted(maps.Keys(f.workspaces)) {
		if row, ok := f.row(id, userID); ok {
			rows = append(rows, db.ListWorkspacesForUserRow(row))
		}
	}
	return rows, nil
}

func (f *fakeRepository) GetForUser(_ context.Context, workspaceID, userID int64) (db.GetWorkspaceForUserRow, error) {
	if err := f.fail["GetForUser"]; err != nil {
		return db.GetWorkspaceForUserRow{}, err
	}
	row, ok := f.row(workspaceID, userID)
	if !ok {
		return db.GetWorkspaceForUserRow{}, ErrNotMember
	}
	return row, nil
}

// row is the workspace as the user sees it, if they are in it.
func (f *fakeRepository) row(workspaceID, userID int64) (db.GetWorkspaceForUserRow, bool) {
	ws, exists := f.workspaces[workspaceID]
	role, isMember := f.roles[membership{workspaceID, userID}]
	if !exists || !isMember {
		return db.GetWorkspaceForUserRow{}, false
	}
	var members int64
	for m := range f.roles {
		if m.workspaceID == workspaceID {
			members++
		}
	}
	return db.GetWorkspaceForUserRow{
		ID: ws.ID, Name: ws.Name, OwnerID: ws.OwnerID, CreatedAt: ws.CreatedAt, UpdatedAt: ws.UpdatedAt,
		Role: string(role), MemberCount: members,
	}, true
}

func (f *fakeRepository) GetCounts(_ context.Context, workspaceID, userID int64) (db.GetWorkspaceCountsRow, error) {
	f.countsUser = userID
	if err := f.fail["GetCounts"]; err != nil {
		return db.GetWorkspaceCountsRow{}, err
	}
	return f.counts[workspaceID], nil
}

// ListRecentActivity answers nil for no activity, like ListForUser.
func (f *fakeRepository) ListRecentActivity(_ context.Context, workspaceID int64, limit int32) ([]db.ListRecentActivityRow, error) {
	if err := f.fail["ListRecentActivity"]; err != nil {
		return nil, err
	}
	f.activityLimit = limit
	return f.activity[workspaceID], nil
}

// UpdateName checks the role as the SQL does, and moves updated_at on by an
// hour.
func (f *fakeRepository) UpdateName(_ context.Context, workspaceID, userID int64, name string) (db.Workspace, error) {
	if err := f.fail["UpdateName"]; err != nil {
		return db.Workspace{}, err
	}
	ws, ok := f.workspaces[workspaceID]
	if !ok || !f.roles[membership{workspaceID, userID}].Can(PermEdit) {
		return db.Workspace{}, ErrNotFound
	}
	ws.Name, ws.UpdatedAt = name, ws.UpdatedAt.Add(time.Hour)
	f.workspaces[workspaceID] = ws
	return ws, nil
}

// Delete checks the owner as the SQL does, deletes the members with the
// workspace, as the CASCADE does, and returns the keys of its files.
func (f *fakeRepository) Delete(_ context.Context, workspaceID, ownerID int64) ([]db.ListWorkspaceFileKeysRow, error) {
	if err := f.fail["Delete"]; err != nil {
		return nil, err
	}
	ws, ok := f.workspaces[workspaceID]
	if !ok || ws.OwnerID != ownerID {
		return nil, ErrNotFound
	}
	delete(f.workspaces, workspaceID)
	for m := range f.roles {
		if m.workspaceID == workspaceID {
			delete(f.roles, m)
		}
	}
	var files []db.ListWorkspaceFileKeysRow
	for _, key := range f.fileKeys[workspaceID] {
		row := db.ListWorkspaceFileKeysRow{FilePath: key}
		if g, ok := f.copies[key]; ok {
			row.GeminiFileName, row.GeminiExpiresAt = g.GeminiFileName, g.GeminiExpiresAt
		}
		files = append(files, row)
	}
	delete(f.fileKeys, workspaceID)
	return files, nil
}

// fakeStorage records the files the service deletes. A key in fail cannot be
// deleted. When it deletes a file, it checks that the file's workspace is
// gone from repo already: the files go only after the rows.
type fakeStorage struct {
	repo    *fakeRepository
	deleted []string
	fail    map[string]error
}

var _ storage.Storage = (*fakeStorage)(nil)

func (f *fakeStorage) Save(context.Context, string, io.Reader, int64) (int64, error) {
	return 0, errors.New("the workspace service never saves a file")
}

func (f *fakeStorage) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("the workspace service never opens a file")
}

func (f *fakeStorage) Delete(_ context.Context, key string) error {
	for id, keys := range f.repo.fileKeys {
		if slices.Contains(keys, key) {
			return fmt.Errorf("file %s deleted while workspace %d still holds it", key, id)
		}
	}
	if err := f.fail[key]; err != nil {
		return err
	}
	f.deleted = append(f.deleted, key)
	return nil
}

// newTestService is NewService on repo, with a fakeStorage and a logger that
// drops everything.
func newTestService(repo *fakeRepository) *Service {
	return NewService(repo, &fakeStorage{repo: repo}, nil, slog.New(slog.DiscardHandler))
}

const (
	msgNotFound  = "Workspace not found"
	msgForbidden = "You don't have permission to do this"
)

// jsonOf is v as the API sends it.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantError fails the test unless err reaches the client as status and
// message.
func wantError(t *testing.T, label string, err error, status int, message string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: got no error, want %d %q", label, status, message)
		return
	}
	if got := response.FromError(err); got.Status != status || got.Message != message {
		t.Errorf("%s: got %d %q (%v), want %d %q", label, got.Status, got.Message, err, status, message)
	}
}

// Create trims the name, stores the workspace with the user as its owner, and
// answers with it as the owner sees it.
func TestCreate(t *testing.T) {
	repo := newFakeRepository()
	got, err := newTestService(repo).Create(context.Background(), editor, "  Genetics \n")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":201,"name":"Genetics","ownerId":2,"role":"owner","memberCount":1,"createdAt":"2026-12-01T05:00:00Z","updatedAt":"2026-12-01T05:00:00Z"}`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if stored := repo.workspaces[got.ID]; stored.Name != "Genetics" || stored.OwnerID != editor {
		t.Errorf("stored %+v, want Genetics owned by user %d", stored, editor)
	}
}

// A name that is empty once trimmed, or longer than the table takes, is
// refused before anything is stored. The limit counts characters, not bytes,
// and the name as it is once trimmed.
func TestCreateChecksTheName(t *testing.T) {
	for _, c := range []struct {
		label   string
		name    string
		message string // "" for a name that is fine
	}{
		{"empty", "", "Name cannot be empty"},
		{"only spaces", " \t\n ", "Name cannot be empty"},
		{"101 characters", strings.Repeat("a", 101), "Name must be at most 100 characters"},
		{"100 characters of 2 bytes", strings.Repeat("é", 100), ""},
		{"100 characters once trimmed", "  " + strings.Repeat("a", 100) + "  ", ""},
	} {
		repo := newFakeRepository()
		_, err := newTestService(repo).Create(context.Background(), editor, c.name)
		if c.message == "" {
			if err != nil {
				t.Errorf("%s: %v", c.label, err)
			}
			continue
		}
		wantError(t, c.label, err, http.StatusBadRequest, c.message)
		if len(repo.workspaces) != 2 {
			t.Errorf("%s: a workspace was stored anyway", c.label)
		}
	}
}

// List sends the user's workspaces with their role in each. A user without
// any gets [], not null.
func TestList(t *testing.T) {
	s := newTestService(newFakeRepository())
	got, err := s.List(context.Background(), editor)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"id":100,"name":"Biology","ownerId":1,"role":"editor","memberCount":3,"createdAt":"2026-12-01T05:00:00Z","updatedAt":"2026-12-01T05:00:00Z"}]`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}

	got, err = s.List(context.Background(), 99)
	if js := jsonOf(t, got); err != nil || js != "[]" {
		t.Errorf("a user without workspaces: got %s, %v; want []", js, err)
	}
}

// Overview is for members only. It sends the workspace, what it holds (the
// chats of the caller only) and its newest activity, of which it asks the
// repository for 10; no activity goes out as [], not null.
func TestOverview(t *testing.T) {
	repo := newFakeRepository()
	repo.counts[workspaceID] = db.GetWorkspaceCountsRow{Members: 3, Workbenches: 2, Resources: 5, Questions: 40, Quizzes: 1, FlashcardSets: 2, Chats: 4}
	repo.activity[workspaceID] = []db.ListRecentActivityRow{{Type: "quiz", ID: 3, Title: "Cells quiz", CreatedAt: fakeTime}}
	s := newTestService(repo)
	ctx := context.Background()

	got, err := s.Overview(ctx, member, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"workspace":{"id":100,"name":"Biology","ownerId":1,"role":"member","memberCount":3,"createdAt":"2026-12-01T05:00:00Z","updatedAt":"2026-12-01T05:00:00Z"},` +
		`"counts":{"members":3,"workbenches":2,"resources":5,"questions":40,"quizzes":1,"flashcardSets":2,"chats":4},` +
		`"recentActivity":[{"type":"quiz","id":3,"title":"Cells quiz","createdAt":"2026-12-01T05:00:00Z"}]}`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if repo.activityLimit != 10 {
		t.Errorf("asked for %d activity items, want 10", repo.activityLimit)
	}
	if repo.countsUser != member {
		t.Errorf("counted the chats of user %d, want the caller's (%d)", repo.countsUser, member)
	}

	got, err = s.Overview(ctx, outsider, otherWorkspaceID)
	if js := jsonOf(t, got); err != nil || !strings.Contains(js, `"recentActivity":[]`) {
		t.Errorf("a workspace without activity: got %s, %v; want recentActivity []", js, err)
	}

	_, err = s.Overview(ctx, outsider, workspaceID)
	wantError(t, "outsider", err, http.StatusNotFound, msgNotFound)
	_, err = s.Overview(ctx, owner, 999)
	wantError(t, "no such workspace", err, http.StatusNotFound, msgNotFound)
}

// Rename is for the owner and editors. It checks the role before the name, so
// an outsider gets 404 even for an empty name, trims the name, and answers
// with the workspace as List sends it.
func TestRename(t *testing.T) {
	repo := newFakeRepository()
	s := newTestService(repo)
	ctx := context.Background()

	got, err := s.Rename(ctx, editor, workspaceID, "  Cells  ")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":100,"name":"Cells","ownerId":1,"role":"editor","memberCount":3,"createdAt":"2026-12-01T05:00:00Z","updatedAt":"2026-12-01T06:00:00Z"}`
	if js := jsonOf(t, got); js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}

	for _, c := range []struct {
		label   string
		userID  int64
		name    string
		status  int
		message string
	}{
		{"member", member, "Mine", http.StatusForbidden, msgForbidden},
		{"outsider", outsider, "Mine", http.StatusNotFound, msgNotFound},
		{"outsider, empty name", outsider, "  ", http.StatusNotFound, msgNotFound},
		{"member, empty name", member, "  ", http.StatusForbidden, msgForbidden},
		{"editor, empty name", editor, "  ", http.StatusBadRequest, "Name cannot be empty"},
	} {
		_, err := s.Rename(ctx, c.userID, workspaceID, c.name)
		wantError(t, c.label, err, c.status, c.message)
	}
	if name := repo.workspaces[workspaceID].Name; name != "Cells" {
		t.Errorf("a refused rename changed the name to %q", name)
	}
}

// Only the owner may delete the workspace; after that it is gone for them too.
func TestDelete(t *testing.T) {
	repo := newFakeRepository()
	s := newTestService(repo)
	ctx := context.Background()

	wantError(t, "editor", s.Delete(ctx, editor, workspaceID), http.StatusForbidden, msgForbidden)
	wantError(t, "member", s.Delete(ctx, member, workspaceID), http.StatusForbidden, msgForbidden)
	wantError(t, "outsider", s.Delete(ctx, outsider, workspaceID), http.StatusNotFound, msgNotFound)
	if _, ok := repo.workspaces[workspaceID]; !ok {
		t.Fatal("deleted by someone other than the owner")
	}

	if err := s.Delete(ctx, owner, workspaceID); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.workspaces[workspaceID]; ok {
		t.Error("the workspace is still there")
	}
	_, err := s.Overview(ctx, owner, workspaceID)
	wantError(t, "overview after the delete", err, http.StatusNotFound, msgNotFound)
}

// Delete deletes the workspace's files too, each one only after the rows are
// gone (fakeStorage checks it). A file that cannot be deleted does not fail
// the delete: a warning names it, and the other files still go. A refused
// delete touches no file.
func TestDeleteDeletesTheFiles(t *testing.T) {
	repo := newFakeRepository()
	keys := []string{"100/a.pdf", "100/b.png", "100/c.txt"}
	repo.fileKeys[workspaceID] = keys
	files := &fakeStorage{repo: repo, fail: map[string]error{"100/b.png": errors.New("permission denied")}}
	var logs bytes.Buffer
	s := NewService(repo, files, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	ctx := context.Background()

	wantError(t, "editor", s.Delete(ctx, editor, workspaceID), http.StatusForbidden, msgForbidden)
	if len(files.deleted) != 0 {
		t.Fatalf("a refused delete deleted the files %v", files.deleted)
	}

	if err := s.Delete(ctx, owner, workspaceID); err != nil {
		t.Fatalf("Delete with a file that cannot be deleted: %v, want nil", err)
	}
	if want := []string{"100/a.pdf", "100/c.txt"}; !slices.Equal(files.deleted, want) {
		t.Errorf("deleted %v, want %v", files.deleted, want)
	}
	for _, want := range []string{"level=WARN", "workspace_id=100", "key=100/b.png", "permission denied"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log has no %q: %s", want, logs.String())
		}
	}
}

// Whatever a repository method answers after Require has let the user in,
// the service maps it: both sentinel errors to the 404, as when the workspace
// is deleted in the meantime, and any other error to a 500 that wraps it.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	down := errors.New("connection reset")
	for _, c := range []struct {
		label  string
		method string // the repository method that fails
		call   func(s *Service) error
	}{
		{"Create", "CreateWithOwner", func(s *Service) error { _, err := s.Create(ctx, owner, "Genetics"); return err }},
		{"List", "ListForUser", func(s *Service) error { _, err := s.List(ctx, owner); return err }},
		{"Overview", "GetMembership", func(s *Service) error { _, err := s.Overview(ctx, owner, workspaceID); return err }},
		{"Overview", "GetForUser", func(s *Service) error { _, err := s.Overview(ctx, owner, workspaceID); return err }},
		{"Overview", "GetCounts", func(s *Service) error { _, err := s.Overview(ctx, owner, workspaceID); return err }},
		{"Overview", "ListRecentActivity", func(s *Service) error { _, err := s.Overview(ctx, owner, workspaceID); return err }},
		{"Rename", "UpdateName", func(s *Service) error { _, err := s.Rename(ctx, owner, workspaceID, "Cells"); return err }},
		{"Rename", "GetForUser", func(s *Service) error { _, err := s.Rename(ctx, owner, workspaceID, "Cells"); return err }},
		{"Delete", "Delete", func(s *Service) error { return s.Delete(ctx, owner, workspaceID) }},
	} {
		for _, repoErr := range []error{ErrNotFound, ErrNotMember, down} {
			repo := newFakeRepository()
			repo.fail = map[string]error{c.method: repoErr}
			err := c.call(newTestService(repo))
			label := c.label + ", " + c.method + " fails with " + repoErr.Error()
			if repoErr != down {
				wantError(t, label, err, http.StatusNotFound, msgNotFound)
				continue
			}
			if !errors.Is(err, down) {
				t.Errorf("%s: got %v, want it to wrap %v", label, err, down)
			}
			wantError(t, label, err, http.StatusInternalServerError, "Internal server error")
		}
	}
}

// fakeCopies records what DeleteCopies gets.
type fakeCopies struct {
	names []string
	args  []any
}

func (f *fakeCopies) DeleteCopies(_ context.Context, names []string, args ...any) {
	f.names = append(f.names, names...)
	f.args = args
}

// Delete hands the files' Gemini copies to be deleted, those that have not
// expired yet, and only once the rows are gone; a refused delete hands none.
func TestDeleteDeletesTheGeminiCopies(t *testing.T) {
	repo := newFakeRepository()
	repo.fileKeys[workspaceID] = []string{"100/a.pdf", "100/b.png", "100/c.txt"}
	a, b := "files/a", "files/b"
	later, earlier := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	repo.copies = map[string]db.ListWorkspaceFileKeysRow{
		"100/a.pdf": {GeminiFileName: &a, GeminiExpiresAt: &later},
		"100/b.png": {GeminiFileName: &b, GeminiExpiresAt: &earlier}, // expired: gone already
	}
	copies := &fakeCopies{}
	s := NewService(repo, &fakeStorage{repo: repo}, copies, slog.New(slog.DiscardHandler))
	ctx := context.Background()

	wantError(t, "editor", s.Delete(ctx, editor, workspaceID), http.StatusForbidden, msgForbidden)
	if len(copies.names) != 0 {
		t.Fatalf("a refused delete handed the copies %v", copies.names)
	}
	if err := s.Delete(ctx, owner, workspaceID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(copies.names, []string{"files/a"}) || !slices.Equal(copies.args, []any{"workspace_id", int64(workspaceID)}) {
		t.Errorf("DeleteCopies got %v with %v, want [files/a] with [workspace_id %d]", copies.names, copies.args, workspaceID)
	}
}
