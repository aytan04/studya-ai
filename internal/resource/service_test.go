package resource

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/workspace"
)

// The fake's people. Workspace 100 has an owner, an editor and a member. The
// outsider is not in it: they own workspace 200.
const (
	owner    int64 = 1
	editor   int64 = 2
	member   int64 = 3
	outsider int64 = 4

	workspaceID      int64 = 100
	otherWorkspaceID int64 = 200
	noResourceID     int64 = 99 // no resource has this id
)

// fakeTime is the fake's clock. It is not in UTC, so the tests see that the
// answers give times in UTC.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// fakeResource is a row of the fake, with the key of its file, its Gemini
// copy (nil: none), and the rest of what GET /resources/:id/content shows.
type fakeResource struct {
	row           db.ListResourcesRow
	key           string
	geminiName    *string
	geminiExpires *time.Time
	reason        *string // extraction_error
	html          *string // content_html
	aiReady       bool
}

// fakeRepository is the Repository in memory. Like the SQL, Create and Delete
// find the workspace only when the user may edit it, and Create keeps the
// limit of maxResources files.
type fakeRepository struct {
	roles     map[int64]map[int64]workspace.Role // workspace id → user id → role
	resources map[int64]fakeResource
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
		},
		resources: map[int64]fakeResource{},
		nextID:    1000,
		fail:      map[string]error{},
	}
}

// add puts a resource in the workspace, with its file under key, as an upload
// does, and returns its id.
func (f *fakeRepository) add(workspaceID int64, name, key string) int64 {
	row, err := f.Create(context.Background(), db.CreateResourceParams{
		WorkspaceID: workspaceID, UploadedByID: f.someEditor(workspaceID), OriginalName: name, FilePath: key,
		MimeType: "application/pdf", SizeBytes: 100, ExtractionStatus: statusPending,
	})
	if err != nil {
		panic(err)
	}
	return row.ID
}

// someEditor is a user who may upload to the workspace.
func (f *fakeRepository) someEditor(workspaceID int64) int64 {
	for userID, role := range f.roles[workspaceID] {
		if role.Can(workspace.PermEdit) {
			return userID
		}
	}
	panic("no one may upload to the workspace")
}

func (f *fakeRepository) count(workspaceID int64) int64 {
	var n int64
	for _, r := range f.resources {
		if r.row.WorkspaceID == workspaceID {
			n++
		}
	}
	return n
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

func (f *fakeRepository) Count(_ context.Context, workspaceID int64) (int64, error) {
	if err := f.fail["Count"]; err != nil {
		return 0, err
	}
	return f.count(workspaceID), nil
}

func (f *fakeRepository) Create(_ context.Context, p db.CreateResourceParams) (db.ListResourcesRow, error) {
	if err := f.fail["Create"]; err != nil {
		return db.ListResourcesRow{}, err
	}
	if !f.roles[p.WorkspaceID][p.UploadedByID].Can(workspace.PermEdit) {
		return db.ListResourcesRow{}, workspace.ErrNotFound
	}
	if f.count(p.WorkspaceID) >= maxResources {
		return db.ListResourcesRow{}, ErrLimitReached
	}
	f.nextID++
	uploader := p.UploadedByID
	row := db.ListResourcesRow{
		ID: f.nextID, WorkspaceID: p.WorkspaceID, UploadedByID: &uploader, OriginalName: p.OriginalName,
		MimeType: p.MimeType, SizeBytes: p.SizeBytes, ExtractionStatus: p.ExtractionStatus,
		CreatedAt: fakeTime.Add(time.Duration(f.nextID) * time.Second),
	}
	f.resources[row.ID] = fakeResource{row: row, key: p.FilePath}
	return row, nil
}

// List answers nil for no resources, the worst a repository may answer: the
// service must still send [].
func (f *fakeRepository) List(_ context.Context, workspaceID int64) ([]db.ListResourcesRow, error) {
	if err := f.fail["List"]; err != nil {
		return nil, err
	}
	var rows []db.ListResourcesRow
	for _, r := range f.resources {
		if r.row.WorkspaceID == workspaceID {
			rows = append(rows, r.row)
		}
	}
	slices.SortFunc(rows, func(a, b db.ListResourcesRow) int { return cmp.Compare(b.ID, a.ID) }) // newest first
	return rows, nil
}

func (f *fakeRepository) GetForUser(_ context.Context, id, userID int64) (db.GetResourceForUserRow, error) {
	if err := f.fail["GetForUser"]; err != nil {
		return db.GetResourceForUserRow{}, err
	}
	r, ok := f.resources[id]
	role, isMember := f.roles[r.row.WorkspaceID][userID]
	if !ok || !isMember {
		return db.GetResourceForUserRow{}, ErrNotFound
	}
	return db.GetResourceForUserRow{ID: id, WorkspaceID: r.row.WorkspaceID, Role: string(role)}, nil
}

func (f *fakeRepository) GetContentForUser(_ context.Context, id, userID int64) (db.GetResourceContentForUserRow, error) {
	if err := f.fail["GetContentForUser"]; err != nil {
		return db.GetResourceContentForUserRow{}, err
	}
	r, ok := f.resources[id]
	role, isMember := f.roles[r.row.WorkspaceID][userID]
	if !ok || !isMember {
		return db.GetResourceContentForUserRow{}, ErrNotFound
	}
	return db.GetResourceContentForUserRow{
		ID: id, OriginalName: r.row.OriginalName, MimeType: r.row.MimeType, ExtractionStatus: r.row.ExtractionStatus,
		ExtractionError: r.reason, ContentHtml: r.html, AiReady: r.aiReady, Role: string(role),
	}, nil
}

// setContent sets how the resource's extraction stands, as the processor
// would.
func (f *fakeRepository) setContent(id int64, status string, html, reason *string, aiReady bool) {
	r := f.resources[id]
	r.row.ExtractionStatus, r.html, r.reason, r.aiReady = status, html, reason, aiReady
	f.resources[id] = r
}

func (f *fakeRepository) Delete(_ context.Context, id, workspaceID, userID int64) (db.DeleteResourceRow, error) {
	if err := f.fail["Delete"]; err != nil {
		return db.DeleteResourceRow{}, err
	}
	r, ok := f.resources[id]
	if !ok || r.row.WorkspaceID != workspaceID || !f.roles[workspaceID][userID].Can(workspace.PermEdit) {
		return db.DeleteResourceRow{}, ErrNotFound
	}
	delete(f.resources, id)
	return db.DeleteResourceRow{FilePath: r.key, GeminiFileName: r.geminiName, GeminiExpiresAt: r.geminiExpires}, nil
}

// testMaxBytes is the largest file the test services take: 2 MB, more than the
// router's 1 MB body limit.
const testMaxBytes = 2 << 20

// newTestService is the service on repo, with a LocalStorage in a temp folder,
// which it returns too, and a logger that writes to logs (nil: nowhere).
func newTestService(t *testing.T, repo Repository, logs io.Writer) (*Service, *storage.LocalStorage) {
	t.Helper()
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	return NewService(repo, files, nil, logger, testMaxBytes), files
}

// filesOf lists the files in the workspace's folder of the storage.
func filesOf(t *testing.T, files *storage.LocalStorage, workspaceID int64) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(files.Root(), strconv.FormatInt(workspaceID, 10)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// readFile returns what the storage holds under key.
func readFile(t *testing.T, files storage.Storage, key string) string {
	t.Helper()
	f, err := files.Open(context.Background(), key)
	if err != nil {
		t.Fatalf("open %s: %v", key, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantAppError fails the test unless err reaches the client as status and
// message.
func wantAppError(t *testing.T, label string, err error, status int, message string) {
	t.Helper()
	var appErr *response.AppError
	if !errors.As(err, &appErr) || appErr.Status != status || appErr.Message != message {
		t.Errorf("%s: got %v, want %d %q", label, err, status, message)
	}
}

// keyOf matches the key storage.NewKey makes for a file of workspace 100 with
// the extension ext.
func keyOf(ext string) *regexp.Regexp {
	return regexp.MustCompile(`^100/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}` + regexp.QuoteMeta(ext) + `$`)
}

// failingSave is a storage whose Save fails with err, as a full disk does.
type failingSave struct {
	storage.Storage
	err error
}

func (f failingSave) Save(context.Context, string, io.Reader, int64) (int64, error) { return 0, f.err }

// failingDelete is a storage whose Delete fails with err, as a disk that
// refuses does.
type failingDelete struct {
	storage.Storage
	err error
}

func (f failingDelete) Delete(context.Context, string) error { return f.err }

// The editor uploads a PDF. The file is in the storage, every byte of it,
// under a key the server made; the row holds that key, the cleaned name, the
// type from the first bytes, the size and the status. The answer is in UTC.
// The file is longer than sniffLen, so the bytes peeked at and the rest must
// join up again.
func TestUpload(t *testing.T) {
	repo := newFakeRepository()
	svc, files := newTestService(t, repo, nil)
	content := pdfFile + strings.Repeat("x", 3*sniffLen)

	got, err := svc.Upload(context.Background(), editor, workspaceID, " ../Cells.PDF ", strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkspaceID != workspaceID || got.OriginalName != "Cells.PDF" || got.MimeType != "application/pdf" ||
		got.SizeBytes != int64(len(content)) || got.ExtractionStatus != statusPending ||
		got.UploadedByID == nil || *got.UploadedByID != editor || got.CreatedAt.Location() != time.UTC {
		t.Errorf("got %+v, want Cells.PDF, a pending PDF of %d bytes, by the editor, in UTC", got, len(content))
	}
	key := repo.resources[got.ID].key
	if !keyOf(".pdf").MatchString(key) {
		t.Errorf("the row's file_path is %q, want 100/<uuid>.pdf", key)
	}
	if stored := readFile(t, files, key); stored != content {
		t.Errorf("the stored file has %d bytes, not the %d uploaded", len(stored), len(content))
	}
}

// Each allowed type keeps the mime type and the status of its kind, and the
// key ends in its extension.
func TestUploadTypes(t *testing.T) {
	for _, tt := range []struct {
		name, content, mimeType, status, ext string
	}{
		{"cell.png", pngFile, "image/png", statusSkipped, ".png"},
		{"cell.JPG", jpegFile, "image/jpeg", statusSkipped, ".jpg"},
		{"cell.jpeg", jpegFile, "image/jpeg", statusSkipped, ".jpeg"},
		{"cell.webp", webpStart, "image/webp", statusSkipped, ".webp"},
		{"notes.txt", text, "text/plain", statusPending, ".txt"},
		{"notes.md", "# Cells\n", "text/plain", statusPending, ".md"},
	} {
		repo := newFakeRepository()
		svc, _ := newTestService(t, repo, nil)
		got, err := svc.Upload(context.Background(), owner, workspaceID, tt.name, strings.NewReader(tt.content))
		if err != nil || got.MimeType != tt.mimeType || got.ExtractionStatus != tt.status {
			t.Errorf("%s: got %+v, %v; want %s, %s", tt.name, got, err, tt.mimeType, tt.status)
			continue
		}
		if key := repo.resources[got.ID].key; !keyOf(tt.ext).MatchString(key) {
			t.Errorf("%s: the key is %q, want one that ends in %s", tt.name, key, tt.ext)
		}
	}
}

// What is refused leaves nothing behind: no row, and no file in the storage.
// Access, the type and the limit are checked before the file is written, so
// Save never runs for them; it runs only for what shows while the file is
// read (too large, not UTF-8), and then keeps nothing. Access comes first,
// so the outsider gets 404 even with a bad file.
func TestUploadRefusals(t *testing.T) {
	const unsupported = "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD"
	for _, tt := range []struct {
		label         string
		userID, ws    int64
		name, content string
		full          bool // the workspace holds maxResources files already
		saves         int  // how many times Save may run
		status        int
		message       string
	}{
		{"an outsider", outsider, workspaceID, "a.pdf", pdfFile, false, 0, http.StatusNotFound, "Workspace not found"},
		{"an outsider, with a bad file", outsider, workspaceID, "a.exe", exeStart, false, 0, http.StatusNotFound, "Workspace not found"},
		{"no such workspace", owner, 999, "a.pdf", pdfFile, false, 0, http.StatusNotFound, "Workspace not found"},
		{"a member", member, workspaceID, "a.pdf", pdfFile, false, 0, http.StatusForbidden, "You don't have permission to do this"},
		{"a PNG named .pdf", editor, workspaceID, "a.pdf", pngFile, false, 0, http.StatusUnsupportedMediaType, unsupported},
		{"a GIF", editor, workspaceID, "a.gif", gifStart, false, 0, http.StatusUnsupportedMediaType, unsupported},
		{"a full workspace", editor, workspaceID, "a.pdf", pdfFile, true, 0, http.StatusConflict, "This workspace has reached the limit of 200 files"},
		{"Latin-1 text", editor, workspaceID, "a.txt", "caf\xe9 au lait", false, 1, http.StatusUnsupportedMediaType, unsupported},
		{"text that breaks late", editor, workspaceID, "a.txt", strings.Repeat("a", 5000) + "\xff", false, 1, http.StatusUnsupportedMediaType, unsupported},
		{"one byte too large", editor, workspaceID, "a.pdf", pdfFile + strings.Repeat("x", testMaxBytes-len(pdfFile)+1), false, 1, http.StatusRequestEntityTooLarge, "File is too large (max 2 MB)"},
	} {
		repo := newFakeRepository()
		if tt.full {
			for i := range maxResources {
				repo.add(workspaceID, "old.pdf", "100/old-"+strconv.Itoa(i)+".pdf")
			}
		}
		rows := len(repo.resources)
		svc, files := newTestService(t, repo, nil)
		counted := &countingSaves{Storage: files}
		svc.files = counted
		_, err := svc.Upload(context.Background(), tt.userID, tt.ws, tt.name, strings.NewReader(tt.content))
		wantAppError(t, tt.label, err, tt.status, tt.message)
		if counted.saves != tt.saves {
			t.Errorf("%s: Save ran %d times, want %d", tt.label, counted.saves, tt.saves)
		}
		if len(repo.resources) != rows {
			t.Errorf("%s: %d rows, want %d", tt.label, len(repo.resources), rows)
		}
		if left := filesOf(t, files, tt.ws); len(left) != 0 {
			t.Errorf("%s: the storage holds %v, want nothing", tt.label, left)
		}
	}
	// A file of exactly the limit is fine.
	svc, _ := newTestService(t, newFakeRepository(), nil)
	if _, err := svc.Upload(context.Background(), editor, workspaceID, "a.pdf", strings.NewReader(pdfFile+strings.Repeat("x", testMaxBytes-len(pdfFile)))); err != nil {
		t.Errorf("a file of exactly %d bytes: %v", testMaxBytes, err)
	}
}

// countingSaves counts the calls of Save, and passes them on.
type countingSaves struct {
	storage.Storage
	saves int
}

func (c *countingSaves) Save(ctx context.Context, key string, r io.Reader, maxBytes int64) (int64, error) {
	c.saves++
	return c.Storage.Save(ctx, key, r, maxBytes)
}

// When the row cannot be inserted, the file is deleted again: no file stays
// on the disk without a row. If even that fails, a warning names the file.
func TestUploadKeepsNoFileWithoutARow(t *testing.T) {
	dbDown := errors.New("connection refused")
	for _, tt := range []struct {
		err     error
		status  int
		message string
	}{
		{ErrLimitReached, http.StatusConflict, "This workspace has reached the limit of 200 files"},
		{workspace.ErrNotFound, http.StatusNotFound, "Workspace not found"},
		{dbDown, http.StatusInternalServerError, "Internal server error"},
	} {
		repo := newFakeRepository()
		repo.fail["Create"] = tt.err
		svc, files := newTestService(t, repo, nil)
		_, err := svc.Upload(context.Background(), editor, workspaceID, "a.pdf", strings.NewReader(pdfFile))
		if got := response.FromError(err); got.Status != tt.status || got.Message != tt.message || (tt.err == dbDown && !errors.Is(err, dbDown)) {
			t.Errorf("Create fails with %v: got %v, want %d %q", tt.err, err, tt.status, tt.message)
		}
		if left := filesOf(t, files, workspaceID); len(left) != 0 {
			t.Errorf("Create fails with %v: the storage holds %v, want nothing", tt.err, left)
		}
	}

	repo := newFakeRepository()
	repo.fail["Create"] = dbDown
	var logs bytes.Buffer
	svc, files := newTestService(t, repo, &logs)
	svc.files = failingDelete{files, errors.New("permission denied")}
	if _, err := svc.Upload(context.Background(), editor, workspaceID, "a.pdf", strings.NewReader(pdfFile)); !errors.Is(err, dbDown) {
		t.Errorf("got %v, want the insert's error", err)
	}
	left := filesOf(t, files, workspaceID)
	if len(left) != 1 {
		t.Fatalf("the storage holds %v, want the one file that could not be deleted", left)
	}
	for _, want := range []string{"level=WARN", "workspace_id=100", "key=100/" + left[0], "permission denied"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log has no %q: %s", want, logs.String())
		}
	}
}

// An upload whose body breaks off: the error the reader gives (handler.go
// makes it a 400) comes back as it is, and nothing is kept. The same when
// the disk fails, as a 500.
func TestUploadThatBreaks(t *testing.T) {
	broken := &response.AppError{Status: http.StatusBadRequest, Message: "The upload did not finish: send the file again"}
	for label, r := range map[string]io.Reader{
		"at once":        iotest.ErrReader(broken),
		"after the head": io.MultiReader(strings.NewReader(pdfFile+strings.Repeat("x", 2*sniffLen)), iotest.ErrReader(broken)),
	} {
		repo := newFakeRepository()
		svc, files := newTestService(t, repo, nil)
		_, err := svc.Upload(context.Background(), editor, workspaceID, "a.pdf", r)
		wantAppError(t, label, err, http.StatusBadRequest, broken.Message)
		if len(repo.resources) != 0 || len(filesOf(t, files, workspaceID)) != 0 {
			t.Errorf("%s: %d rows and the files %v are left, want none", label, len(repo.resources), filesOf(t, files, workspaceID))
		}
	}

	repo := newFakeRepository()
	svc, files := newTestService(t, repo, nil)
	diskFull := errors.New("no space left on device")
	svc.files = failingSave{files, diskFull}
	_, err := svc.Upload(context.Background(), editor, workspaceID, "a.pdf", strings.NewReader(pdfFile))
	if got := response.FromError(err); got.Status != http.StatusInternalServerError || !errors.Is(err, diskFull) {
		t.Errorf("a full disk: got %v (%d), want a 500 that keeps the cause", err, got.Status)
	}
	if len(repo.resources) != 0 {
		t.Errorf("a full disk: %d rows, want none", len(repo.resources))
	}
}

// List gives the workspace's files, newest first, in UTC, to any member; an
// empty workspace gives [], not nil; an outsider gets 404.
func TestList(t *testing.T) {
	repo := newFakeRepository()
	first := repo.add(workspaceID, "a.pdf", "100/a.pdf")
	second := repo.add(workspaceID, "b.pdf", "100/b.pdf")
	repo.add(otherWorkspaceID, "other.pdf", "200/other.pdf")
	svc, _ := newTestService(t, repo, nil)
	ctx := context.Background()

	list, err := svc.List(ctx, member, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range list {
		ids = append(ids, r.ID)
		if r.CreatedAt.Location() != time.UTC {
			t.Errorf("resource %d: created at %v, want UTC", r.ID, r.CreatedAt)
		}
	}
	if !slices.Equal(ids, []int64{second, first}) {
		t.Errorf("listed %v, want %v: newest first, none of another workspace", ids, []int64{second, first})
	}

	repo.resources = map[int64]fakeResource{}
	if empty, err := svc.List(ctx, owner, workspaceID); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("an empty workspace: got %#v, %v; want [], nil", empty, err)
	}
	_, err = svc.List(ctx, outsider, workspaceID)
	wantAppError(t, "an outsider", err, http.StatusNotFound, "Workspace not found")
}

// Delete deletes the row, then the file. Only the owner and editors may; to
// an outsider, a resource of another workspace does not exist.
func TestDelete(t *testing.T) {
	repo := newFakeRepository()
	svc, files := newTestService(t, repo, nil)
	ctx := context.Background()
	key := storage.NewKey(workspaceID, ".pdf")
	if _, err := files.Save(ctx, key, strings.NewReader(pdfFile), testMaxBytes); err != nil {
		t.Fatal(err)
	}
	id := repo.add(workspaceID, "a.pdf", key)

	wantAppError(t, "an outsider", svc.Delete(ctx, outsider, id), http.StatusNotFound, "Resource not found")
	wantAppError(t, "no such resource", svc.Delete(ctx, owner, noResourceID), http.StatusNotFound, "Resource not found")
	wantAppError(t, "a member", svc.Delete(ctx, member, id), http.StatusForbidden, "You don't have permission to do this")
	if _, ok := repo.resources[id]; !ok || len(filesOf(t, files, workspaceID)) != 1 {
		t.Fatal("a refused delete deleted the row or the file")
	}

	if err := svc.Delete(ctx, editor, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.resources[id]; ok {
		t.Error("the row is still there")
	}
	if _, err := files.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("opening the file after the delete: %v, want storage.ErrNotFound", err)
	}
	wantAppError(t, "deleted again", svc.Delete(ctx, editor, id), http.StatusNotFound, "Resource not found")
}

// A file that is missing, or cannot be deleted, does not fail the delete: the
// row is gone already. A missing file is what a delete wants anyway, so it
// gives no warning (Storage.Delete answers nil for it). For one that cannot be
// deleted, a warning gives the resource's id and the key.
func TestDeleteWhenTheFileDoesNotGo(t *testing.T) {
	repo := newFakeRepository()
	var quiet bytes.Buffer
	svc, _ := newTestService(t, repo, &quiet)
	missing := repo.add(workspaceID, "gone.pdf", storage.NewKey(workspaceID, ".pdf"))
	if err := svc.Delete(context.Background(), editor, missing); err != nil {
		t.Errorf("a resource whose file is missing: %v, want nil", err)
	}
	if quiet.Len() != 0 {
		t.Errorf("a missing file was logged: %s", quiet.String())
	}

	var logs bytes.Buffer
	svc, files := newTestService(t, repo, &logs)
	svc.files = failingDelete{files, errors.New("permission denied")}
	id := repo.add(workspaceID, "stuck.pdf", "100/stuck.pdf")
	if err := svc.Delete(context.Background(), editor, id); err != nil {
		t.Errorf("a file that cannot be deleted: %v, want nil", err)
	}
	if _, ok := repo.resources[id]; ok {
		t.Error("the row is still there")
	}
	for _, want := range []string{"level=WARN", "resource_id=" + strconv.FormatInt(id, 10), "key=100/stuck.pdf", "permission denied"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log has no %q: %s", want, logs.String())
		}
	}
}

// Every error of the repository becomes the right answer: its sentinels the
// 404 or 409 they stand for, anything else a 500 that keeps the cause.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	dbDown := errors.New("connection refused")
	calls := map[string]func(svc *Service, id int64) error{
		"Upload": func(svc *Service, _ int64) error {
			_, err := svc.Upload(ctx, editor, workspaceID, "a.pdf", strings.NewReader(pdfFile))
			return err
		},
		"List": func(svc *Service, _ int64) error {
			_, err := svc.List(ctx, editor, workspaceID)
			return err
		},
		"Delete": func(svc *Service, id int64) error {
			return svc.Delete(ctx, editor, id)
		},
		"Content": func(svc *Service, id int64) error {
			_, err := svc.Content(ctx, member, id)
			return err
		},
	}
	for _, tt := range []struct {
		call, fails string // the service method called, the repository method that fails
		err         error
		status      int
		message     string
	}{
		{"Upload", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"List", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"Upload", "Create", ErrLimitReached, http.StatusConflict, "This workspace has reached the limit of 200 files"},
		{"Upload", "Create", workspace.ErrNotFound, http.StatusNotFound, "Workspace not found"},
		{"Delete", "GetForUser", ErrNotFound, http.StatusNotFound, "Resource not found"},
		// The SQL found nothing it may delete: the resource was deleted, or the
		// user lost the right, after GetForUser.
		{"Delete", "Delete", ErrNotFound, http.StatusNotFound, "Resource not found"},
		{"Upload", "GetMembership", dbDown, http.StatusInternalServerError, ""},
		{"Upload", "Count", dbDown, http.StatusInternalServerError, ""},
		{"Upload", "Create", dbDown, http.StatusInternalServerError, ""},
		{"List", "List", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "Delete", dbDown, http.StatusInternalServerError, ""},
		{"Content", "GetContentForUser", ErrNotFound, http.StatusNotFound, "Resource not found"},
		{"Content", "GetContentForUser", dbDown, http.StatusInternalServerError, ""},
	} {
		label := tt.call + ", when " + tt.fails + " fails with " + tt.err.Error()
		repo := newFakeRepository()
		id := repo.add(workspaceID, "a.pdf", "100/a.pdf")
		repo.fail[tt.fails] = tt.err
		svc, _ := newTestService(t, repo, nil)
		err := calls[tt.call](svc, id)
		if tt.status != http.StatusInternalServerError {
			wantAppError(t, label, err, tt.status, tt.message)
			continue
		}
		if got := response.FromError(err); got.Status != http.StatusInternalServerError || !errors.Is(err, dbDown) {
			t.Errorf("%s: got %v (%d), want a 500 that keeps the cause", label, err, got.Status)
		}
	}
}

// A warning names the resource and its key, never where the file is on the
// disk. Here the real LocalStorage fails: a folder that is not empty sits
// where the file should be, so it cannot be removed.
func TestWarningsHoldNoDiskPath(t *testing.T) {
	repo := newFakeRepository()
	var logs bytes.Buffer
	svc, files := newTestService(t, repo, &logs)
	if err := os.MkdirAll(filepath.Join(files.Root(), "100", "stuck.pdf", "inside"), 0o750); err != nil {
		t.Fatal(err)
	}
	id := repo.add(workspaceID, "stuck.pdf", "100/stuck.pdf")
	if err := svc.Delete(context.Background(), editor, id); err != nil {
		t.Fatalf("Delete: %v, want nil", err)
	}
	got := logs.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, "resource_id="+strconv.FormatInt(id, 10)) {
		t.Errorf("no warning with the resource's id: %s", got)
	}
	// The logger quotes the error as strconv.Quote does, which doubles each \
	// of a Windows path: look for the root as it is, and as quoted.
	quoted := strconv.Quote(files.Root())
	for _, root := range []string{files.Root(), quoted[1 : len(quoted)-1]} {
		if strings.Contains(got, root) {
			t.Errorf("the warning holds the disk path %s: %s", root, got)
		}
	}
}

// newServiceWithProcessor is the service on repo with a Processor that is not
// started, on gemini: the tests see what the service asks of it.
func newServiceWithProcessor(t *testing.T, repo Repository, gemini *aitest.FakeFileStore) (*Service, *Processor) {
	t.Helper()
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	proc := NewProcessor(&fakeProcessorRepo{rows: map[int64]*fakeProcRow{}, fail: map[string]error{}}, files, gemini, logger, 1)
	return NewService(repo, files, proc, logger, testMaxBytes), proc
}

// An upload asks the processor to work on the new resource.
func TestUploadQueuesTheNewResource(t *testing.T) {
	svc, proc := newServiceWithProcessor(t, newFakeRepository(), &aitest.FakeFileStore{})
	res, err := svc.Upload(context.Background(), editor, workspaceID, "notes.txt", strings.NewReader("Some notes"))
	if err != nil {
		t.Fatal(err)
	}
	if got := drain(proc); !slices.Equal(got, []int64{res.ID}) {
		t.Errorf("queued %v, want the new resource %d", got, res.ID)
	}
}

// A delete deletes the resource's Gemini copy too, in the background, when
// the copy has not expired yet: an expired one is gone already.
func TestDeleteDeletesTheGeminiCopy(t *testing.T) {
	repo := newFakeRepository()
	gemini := &aitest.FakeFileStore{}
	svc, proc := newServiceWithProcessor(t, repo, gemini)
	withCopy := func(name string, expires time.Time) int64 {
		id := repo.add(workspaceID, name+".pdf", "100/"+name+".pdf")
		r := repo.resources[id]
		r.geminiName, r.geminiExpires = &name, &expires
		repo.resources[id] = r
		return id
	}
	live := withCopy("files/live", time.Now().Add(time.Hour))
	expired := withCopy("files/expired", time.Now().Add(-time.Hour))
	none := repo.add(workspaceID, "none.pdf", "100/none.pdf")

	ctx := context.Background()
	for _, id := range []int64{live, expired, none} {
		if err := svc.Delete(ctx, editor, id); err != nil {
			t.Fatal(err)
		}
	}
	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := proc.Stop(stopCtx); err != nil { // waits for the background delete
		t.Fatal(err)
	}
	if got := gemini.Deleted(); !slices.Equal(got, []string{"files/live"}) {
		t.Errorf("deleted %v, want only the live copy", got)
	}
}

// Without a processor there are no Gemini copies to give.
func TestEnsureGeminiFileWithoutAProcessor(t *testing.T) {
	svc, _ := newTestService(t, newFakeRepository(), nil)
	if _, err := svc.EnsureGeminiFile(context.Background(), Resource{ID: 1}); !errors.Is(err, ai.ErrNotConfigured) {
		t.Errorf("err = %v, want ai.ErrNotConfigured", err)
	}
}

// Content gives the HTML only once the extraction is done, and never as "":
// null otherwise, with hasText false. The reason of a failed extraction and
// aiReady pass as they are.
func TestContent(t *testing.T) {
	html, empty, reason := "<p>Cells</p>", "", "This file could not be read"
	for _, tt := range []struct {
		label   string
		status  string
		html    *string
		reason  *string
		aiReady bool
		want    ContentResponse // its ID, name and type are the resource's
	}{
		{"done, with text", statusDone, &html, nil, true, ContentResponse{ExtractionStatus: statusDone, HasText: true, HTML: &html, AIReady: true}},
		{"done, without text", statusDone, nil, nil, true, ContentResponse{ExtractionStatus: statusDone, AIReady: true}},
		{"done, with an empty text", statusDone, &empty, nil, false, ContentResponse{ExtractionStatus: statusDone}},
		{"pending", statusPending, nil, nil, false, ContentResponse{ExtractionStatus: statusPending}},
		{"processing, with HTML from before", statusProcessing, &html, nil, false, ContentResponse{ExtractionStatus: statusProcessing}},
		{"failed", statusFailed, nil, &reason, true, ContentResponse{ExtractionStatus: statusFailed, ExtractionError: &reason, AIReady: true}},
		{"an image", statusSkipped, nil, nil, true, ContentResponse{ExtractionStatus: statusSkipped, AIReady: true}},
	} {
		repo := newFakeRepository()
		id := repo.add(workspaceID, "cells.pdf", "100/cells.pdf")
		repo.setContent(id, tt.status, tt.html, tt.reason, tt.aiReady)
		svc, _ := newTestService(t, repo, nil)
		got, err := svc.Content(context.Background(), member, id)
		tt.want.ID, tt.want.OriginalName, tt.want.MimeType = id, "cells.pdf", "application/pdf"
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: Content = %+v, %v\nwant %+v", tt.label, got, err, tt.want)
		}
	}
}

// Every member of the workspace may read a file's content. For anyone else,
// the file does not exist.
func TestContentByRole(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepository()
	id := repo.add(workspaceID, "cells.pdf", "100/cells.pdf")
	svc, _ := newTestService(t, repo, nil)
	for _, userID := range []int64{owner, editor, member} {
		if _, err := svc.Content(ctx, userID, id); err != nil {
			t.Errorf("user %d: %v, want the content", userID, err)
		}
	}
	_, err := svc.Content(ctx, outsider, id)
	wantAppError(t, "the outsider", err, http.StatusNotFound, "Resource not found")
	_, err = svc.Content(ctx, owner, noResourceID)
	wantAppError(t, "no such resource", err, http.StatusNotFound, "Resource not found")
}
