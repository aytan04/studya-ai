package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/resourcegroup"
	"github.com/aytan04/studya/internal/storage"
)

// checklist is the real router with every middleware, the real repositories
// on Postgres, and a LocalStorage in a temp folder: the app as main builds it,
// with MAX_UPLOAD_MB=1 so that a file too large is small.
type checklist struct {
	t      *testing.T
	r      *gin.Engine
	pool   *pgxpool.Pool
	tokens *auth.TokenManager
	files  *storage.LocalStorage
}

func newChecklist(t *testing.T) checklist {
	t.Helper()
	return newChecklistWith(t, nil)
}

// newChecklistWith is newChecklist, but change, if not nil, may change the
// router's Deps before the router is built: to add a Processor, say.
func newChecklistWith(t *testing.T, change func(*Deps)) checklist {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	pool, err := database.NewPostgres(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	cfg.MaxUploadMB = 1
	tokens := auth.NewTokenManager(cfg)
	d := Deps{
		Config:    cfg,
		Logger:    slog.New(slog.DiscardHandler),
		DB:        pool,
		Queries:   db.New(pool),
		Tokens:    tokens,
		Blocklist: auth.NewRedisBlocklist(rdb),
		Storage:   files,
	}
	if change != nil {
		change(&d)
	}
	return checklist{t: t, r: NewRouter(d), pool: pool, tokens: tokens, files: files}
}

// user makes a user who is deleted when the test ends, and with them their
// workspaces and all in them.
func (c checklist) user() int64 {
	c.t.Helper()
	u, err := db.New(c.pool).CreateUser(context.Background(), db.CreateUserParams{
		Email: "checklist-" + strings.ToLower(rand.Text()) + "@example.com",
		Name:  "Checklist user",
	})
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _, _ = c.pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", u.ID) })
	return u.ID
}

// send sends method path with body as userID (0: no token), and returns the
// status and the body.
func (c checklist) send(userID int64, method, path, contentType string, body io.Reader) (int, []byte) {
	c.t.Helper()
	req := httptest.NewRequest(method, "/api/v1"+path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if userID != 0 {
		pair, err := c.tokens.Issue(userID)
		if err != nil {
			c.t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	}
	rec := httptest.NewRecorder()
	c.r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// json sends a JSON body, and fails the test unless the status is want.
func (c checklist) json(label string, userID int64, method, path, body string, want int) []byte {
	c.t.Helper()
	status, got := c.send(userID, method, path, "application/json", strings.NewReader(body))
	if status != want {
		c.t.Errorf("%s: got %d %s, want %d", label, status, got, want)
	}
	return got
}

// upload sends name and content as the form field "file", and fails the
// test unless the status is want.
func (c checklist) upload(label string, userID, workspaceID int64, name, content string, want int) []byte {
	c.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := io.WriteString(part, content); err != nil {
		c.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		c.t.Fatal(err)
	}
	status, got := c.send(userID, http.MethodPost, fmt.Sprintf("/resources/upload?workspaceId=%d", workspaceID), w.FormDataContentType(), &buf)
	if status != want {
		c.t.Errorf("%s: got %d %s, want %d", label, status, got, want)
	}
	return got
}

// filesOf lists the files of the workspace in the storage's folder.
func (c checklist) filesOf(workspaceID int64) []string {
	c.t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.files.Root(), strconv.FormatInt(workspaceID, 10)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// data decodes the data of a success body into v.
func (c checklist) data(body []byte, v any) {
	c.t.Helper()
	envelope := struct {
		Data json.RawMessage `json:"data"`
	}{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		c.t.Fatalf("cannot decode %s: %v", body, err)
	}
	if err := json.Unmarshal(envelope.Data, v); err != nil {
		c.t.Fatalf("cannot decode the data of %s: %v", body, err)
	}
}

// message is the message of an error body.
func (c checklist) message(body []byte) string {
	c.t.Helper()
	var f struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		c.t.Fatalf("cannot decode %s: %v", body, err)
	}
	return f.Message
}

// The Day 10 check list (HOW I WILL CHECK IT), steps 2 to 11, in code: A owns
// the workspace, B is a member, C an outsider with a workspace of their own.
func TestDay10ChecklistWithPostgres(t *testing.T) {
	c := newChecklist(t)
	ctx := context.Background()
	a, b, outsider := c.user(), c.user(), c.user()
	const pdf = "%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n"
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	pngFile := pngBuf.String()

	// 2. A's workspace, with B in it as a member; C's own workspace, with a
	// file in it.
	var ws, otherWS struct{ ID int64 }
	c.data(c.json("A creates a workspace", a, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &ws)
	c.data(c.json("C creates a workspace", outsider, http.MethodPost, "/workspaces", `{"name":"Mine"}`, http.StatusCreated), &otherWS)
	if _, err := c.pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", ws.ID, b); err != nil {
		t.Fatal(err)
	}
	c.upload("C uploads to their own workspace", outsider, otherWS.ID, "mine.pdf", pdf, http.StatusCreated)
	if status, body := c.send(0, http.MethodGet, fmt.Sprintf("/resources?workspaceId=%d", ws.ID), "", nil); status != http.StatusUnauthorized {
		t.Errorf("no token: got %d %s, want 401", status, body)
	}

	// 3. A uploads a PDF: 201, pending, and the file is on the disk under
	// <workspace id>/, with its key in the row.
	var notes resource.ResourceResponse
	c.data(c.upload("A uploads a PDF", a, ws.ID, "notes.pdf", pdf, http.StatusCreated), &notes)
	var key string
	if err := c.pool.QueryRow(ctx, "SELECT file_path FROM resources WHERE id = $1", notes.ID).Scan(&key); err != nil {
		t.Fatalf("the PDF's row: %v", err)
	}
	if notes.ExtractionStatus != "pending" || !strings.HasPrefix(key, fmt.Sprintf("%d/", ws.ID)) || len(c.filesOf(ws.ID)) != 1 {
		t.Errorf("the PDF: %+v under %q, files %v; want pending, under %d/, one file", notes, key, c.filesOf(ws.ID), ws.ID)
	}

	// 4. A text file, with a path in its name, and a PNG: 201; the name keeps
	// only its last part, the PNG is skipped.
	var txt, img resource.ResourceResponse
	c.data(c.upload("A uploads a text file", a, ws.ID, "../../etc/passwd.txt", "Cells are the units of life.\n", http.StatusCreated), &txt)
	c.data(c.upload("A uploads a PNG", a, ws.ID, "cell.png", pngFile, http.StatusCreated), &img)
	if txt.OriginalName != "passwd.txt" || img.ExtractionStatus != "skipped" {
		t.Errorf("the text file is %q, the PNG %q; want passwd.txt, skipped", txt.OriginalName, img.ExtractionStatus)
	}

	// 5 and 6. A PNG renamed to fake.pdf is 415; a file over MAX_UPLOAD_MB is
	// 413. Neither leaves a file or a row.
	got := c.upload("a PNG named fake.pdf", a, ws.ID, "fake.pdf", pngFile, http.StatusUnsupportedMediaType)
	if m := c.message(got); m != "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD" {
		t.Errorf("fake.pdf: %q", m)
	}
	got = c.upload("a file too large", a, ws.ID, "big.txt", strings.Repeat("a", 1<<20+1), http.StatusRequestEntityTooLarge)
	if m := c.message(got); m != "File is too large (max 1 MB)" {
		t.Errorf("big.txt: %q", m)
	}
	if n := len(c.filesOf(ws.ID)); n != 3 {
		t.Errorf("after the refused uploads, %d files, want 3", n)
	}

	// 7. B, a member, may not upload; to C, the workspace does not exist.
	c.upload("B uploads", b, ws.ID, "b.pdf", pdf, http.StatusForbidden)
	if status, body := c.send(outsider, http.MethodGet, fmt.Sprintf("/resources?workspaceId=%d", ws.ID), "", nil); status != http.StatusNotFound || c.message(body) != "Workspace not found" {
		t.Errorf("C lists A's files: got %d %s, want 404 Workspace not found", status, body)
	}

	// 8. The list: 3 files, and nothing says where they are.
	listed := c.json("A lists", a, http.MethodGet, fmt.Sprintf("/resources?workspaceId=%d", ws.ID), "", http.StatusOK)
	var list []resource.ResourceResponse
	c.data(listed, &list)
	if len(list) != 3 || strings.Contains(string(listed), "filePath") || strings.Contains(string(listed), key) {
		t.Errorf("A lists: got %s, want 3 files and no file path", listed)
	}

	// 9. A group, Week 1, with the PDF in it.
	var group resourcegroup.GroupResponse
	c.data(c.json("A creates a group", a, http.MethodPost, "/resource-groups", fmt.Sprintf(`{"workspaceId":%d,"name":"Week 1"}`, ws.ID), http.StatusCreated), &group)
	c.json("A adds the PDF", a, http.MethodPost, fmt.Sprintf("/resource-groups/%d/resources/%d", group.ID, notes.ID), "", http.StatusOK)
	var groups []resourcegroup.GroupResponse
	c.data(c.json("A lists the groups", a, http.MethodGet, fmt.Sprintf("/resource-groups?workspaceId=%d", ws.ID), "", http.StatusOK), &groups)
	if len(groups) != 1 || len(groups[0].ResourceIDs) != 1 || groups[0].ResourceIDs[0] != notes.ID {
		t.Errorf("the groups: %+v, want Week 1 with the PDF", groups)
	}

	// 10. A deletes the PDF: its file and its row are gone, and the group
	// holds nothing.
	c.json("A deletes the PDF", a, http.MethodDelete, fmt.Sprintf("/resources/%d", notes.ID), "", http.StatusOK)
	if _, err := c.files.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("the PDF's file after the delete: %v, want gone", err)
	}
	var rows int64
	if err := c.pool.QueryRow(ctx, "SELECT count(*) FROM resources WHERE id = $1", notes.ID).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the PDF's row after the delete: %d rows, %v; want none", rows, err)
	}
	c.data(c.json("A lists the groups again", a, http.MethodGet, fmt.Sprintf("/resource-groups?workspaceId=%d", ws.ID), "", http.StatusOK), &groups)
	if len(groups) != 1 || groups[0].ResourceIDs == nil || len(groups[0].ResourceIDs) != 0 {
		t.Errorf("the groups after the delete: %+v, want Week 1 with resourceIds []", groups)
	}

	// (Not in the list.) With 200 files, the 201st is 409, and leaves nothing.
	if _, err := c.pool.Exec(ctx, `INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes)
		SELECT $1, 'old.pdf', 'old/' || i, 'application/pdf', 1 FROM generate_series(1, 198) i`, ws.ID); err != nil {
		t.Fatal(err)
	}
	got = c.upload("the 201st file", a, ws.ID, "one-more.pdf", pdf, http.StatusConflict)
	if m := c.message(got); m != "This workspace has reached the limit of 200 files" || len(c.filesOf(ws.ID)) != 2 {
		t.Errorf("the 201st file: %q, files %v; want the limit, and 2 files", m, c.filesOf(ws.ID))
	}

	// 11. A deletes the workspace: its files are gone; C's file stays.
	c.json("A deletes the workspace", a, http.MethodDelete, fmt.Sprintf("/workspaces/%d", ws.ID), "", http.StatusOK)
	if left := c.filesOf(ws.ID); len(left) != 0 {
		t.Errorf("after the workspace delete, its folder holds %v, want nothing", left)
	}
	if left := c.filesOf(otherWS.ID); len(left) != 1 {
		t.Errorf("after A's workspace delete, C's folder holds %v, want C's file", left)
	}
}
