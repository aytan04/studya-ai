package resource

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	os.Exit(m.Run())
}

// notRevoked is a blocklist without a single token on it.
type notRevoked struct{}

func (notRevoked) Revoke(context.Context, string, time.Time) error { return nil }
func (notRevoked) IsRevoked(context.Context, string) (bool, error) { return false, nil }

// testAPI is the resource routes behind the real RequireAuth and, as in the
// router, the request log and a 1 MB BodyLimit on every request, on repo: the
// fake one here, the real one on Postgres in integration_test.go. The files
// go to a LocalStorage in a temp folder; the logs, the service's warnings and
// the request log, to logs.
type testAPI struct {
	r      *gin.Engine
	tokens *auth.TokenManager
	svc    *Service
	files  *storage.LocalStorage
	logs   *bytes.Buffer
}

func newTestAPI(t *testing.T, repo Repository) testAPI {
	t.Helper()
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	logs := &bytes.Buffer{}
	svc, files := newTestService(t, repo, logs)
	r := gin.New()
	r.Use(middleware.Logger(svc.logger), middleware.ErrorHandler(), middleware.BodyLimit(middleware.DefaultBodyLimit))
	signedIn := gin.HandlersChain{auth.NewAuthenticator(tokens, notRevoked{}, svc.logger).RequireAuth()}
	RegisterRoutes(r, NewHandler(svc), signedIn, func(*gin.Context) {})
	return testAPI{r: r, tokens: tokens, svc: svc, files: files, logs: logs}
}

// token is an access token for userID.
func (a testAPI) token(t *testing.T, userID int64) string {
	t.Helper()
	pair, err := a.tokens.Issue(userID)
	if err != nil {
		t.Fatal(err)
	}
	return pair.AccessToken
}

// call sends method path with body of contentType, signed in as userID, and
// returns the status and the body.
func (a testAPI) call(t *testing.T, userID int64, method, path, contentType string, body io.Reader) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+a.token(t, userID))
	rec := httptest.NewRecorder()
	a.r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// formPart is one part of a multipart form: a file when filename is not "".
// contentType, if not "", is the type the part says it is.
type formPart struct {
	field, filename, content, contentType string
}

// form builds the multipart/form-data body of parts, and its Content-Type.
func form(t *testing.T, parts ...formPart) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		disposition := fmt.Sprintf(`form-data; name=%q`, p.field)
		if p.filename != "" {
			disposition += fmt.Sprintf(`; filename=%q`, p.filename)
		}
		h.Set("Content-Disposition", disposition)
		if p.contentType != "" {
			h.Set("Content-Type", p.contentType)
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(pw, p.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), w.FormDataContentType()
}

// upload posts parts to /resources/upload?<query> as userID.
func (a testAPI) upload(t *testing.T, userID int64, query string, parts ...formPart) (int, []byte) {
	t.Helper()
	body, contentType := form(t, parts...)
	return a.call(t, userID, http.MethodPost, "/resources/upload?"+query, contentType, strings.NewReader(body))
}

// success is the body of a 2xx answer, with its data as D.
type success[D any] struct {
	Success bool `json:"success"`
	Data    D    `json:"data"`
}

func decode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("cannot decode the body (%v): %s", err, body)
	}
}

// wantFailure fails the test unless the answer is status with message, and,
// if field is not "", one field error that names field.
func wantFailure(t *testing.T, label string, status int, body []byte, wantStatus int, message, field string) {
	t.Helper()
	var got response.Failure
	decode(t, body, &got)
	if status != wantStatus || got.Message != message || (field != "" && (len(got.Errors) != 1 || got.Errors[0].Field != field)) {
		t.Errorf("%s: got %d %s, want %d %q about %q", label, status, body, wantStatus, message, field)
	}
}

var ws = fmt.Sprintf("workspaceId=%d", workspaceID)

// An upload answers 201 with the resource, in exactly the fields the frontend
// reads: none of the internal columns.
func TestUploadAnswersTheResource(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	status, body := api.upload(t, editor, ws, formPart{field: "file", filename: "Cells.pdf", content: pdfFile})
	if status != http.StatusCreated {
		t.Fatalf("got %d %s, want 201", status, body)
	}
	var got success[map[string]any]
	decode(t, body, &got)
	want := []string{"createdAt", "extractionStatus", "id", "mimeType", "originalName", "sizeBytes", "uploadedById", "workspaceId"}
	if keys := slices.Sorted(maps.Keys(got.Data)); !got.Success || !slices.Equal(keys, want) {
		t.Errorf("got the fields %v, want %v", keys, want)
	}
	if got.Data["originalName"] != "Cells.pdf" || got.Data["mimeType"] != "application/pdf" || got.Data["uploadedById"] != float64(editor) {
		t.Errorf("got %v, want Cells.pdf, a PDF, by the editor", got.Data)
	}
}

// GET /resources/:id/content answers any member with the file's content, in
// exactly the fields the frontend reads: never where the file is, or its
// Gemini copy. For anyone else, the file does not exist.
func TestContentRoute(t *testing.T) {
	repo := newFakeRepository()
	done := repo.add(workspaceID, "cells.pdf", "100/cells.pdf")
	html := "<section data-page=\"1\"><p>Cells</p></section>"
	repo.setContent(done, statusDone, &html, nil, true)
	pending := repo.add(workspaceID, "later.pdf", "100/later.pdf")
	api := newTestAPI(t, repo)
	get := func(userID, id int64) (int, []byte, map[string]any) {
		t.Helper()
		status, body := api.call(t, userID, http.MethodGet, fmt.Sprintf("/resources/%d/content", id), "", nil)
		var got success[map[string]any]
		if status == http.StatusOK {
			decode(t, body, &got)
		}
		return status, body, got.Data
	}

	want := []string{"aiReady", "extractionError", "extractionStatus", "hasText", "html", "id", "mimeType", "originalName"}
	for _, userID := range []int64{owner, member} {
		status, body, data := get(userID, done)
		if keys := slices.Sorted(maps.Keys(data)); status != http.StatusOK || !slices.Equal(keys, want) {
			t.Errorf("user %d: got %d %s, want 200 with the fields %v", userID, status, body, want)
		}
		if data["html"] != html || data["hasText"] != true || data["aiReady"] != true || data["extractionError"] != nil ||
			data["extractionStatus"] != statusDone || data["originalName"] != "cells.pdf" {
			t.Errorf("user %d: got %v", userID, data)
		}
	}
	if status, body, data := get(member, pending); status != http.StatusOK || data["html"] != nil ||
		data["hasText"] != false || data["aiReady"] != false || data["extractionStatus"] != statusPending {
		t.Errorf("a pending file: got %d %s, want 200 with html null", status, body)
	}

	status, body, _ := get(outsider, done)
	wantFailure(t, "the outsider", status, body, http.StatusNotFound, "Resource not found", "")
	status, body, _ = get(owner, noResourceID)
	wantFailure(t, "no such resource", status, body, http.StatusNotFound, "Resource not found", "")
	status, body = api.call(t, owner, http.MethodGet, "/resources/abc/content", "", nil)
	wantFailure(t, "a bad id", status, body, http.StatusBadRequest, "Invalid id", "")
}

// The file is the first part named "file" that has a file name. Other parts
// are skipped; with none such, or a body that is not multipart, it is 400.
func TestUploadNeedsAFile(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	noFile := "No file uploaded (form field 'file')"
	for _, tt := range []struct {
		label string
		parts []formPart
	}{
		{"an empty form", nil},
		{"a field named file, with no file name", []formPart{{field: "file", content: pdfFile}}},
		{"a file in another field", []formPart{{field: "document", filename: "a.pdf", content: pdfFile}}},
	} {
		status, body := api.upload(t, editor, ws, tt.parts...)
		wantFailure(t, tt.label, status, body, http.StatusBadRequest, noFile, "")
	}
	for label, contentType := range map[string]string{"JSON": "application/json", "no Content-Type": ""} {
		status, body := api.call(t, editor, http.MethodPost, "/resources/upload?"+ws, contentType, strings.NewReader(`{"file":"a.pdf"}`))
		wantFailure(t, label, status, body, http.StatusBadRequest, noFile, "")
	}

	// A field before the file, and a second file after it: the first file is
	// the one saved.
	status, body := api.upload(t, editor, ws,
		formPart{field: "title", content: "Cells"},
		formPart{field: "file", filename: "first.txt", content: "first"},
		formPart{field: "file", filename: "second.txt", content: "second"})
	var got success[ResourceResponse]
	decode(t, body, &got)
	if status != http.StatusCreated || got.Data.OriginalName != "first.txt" || got.Data.SizeBytes != 5 {
		t.Errorf("got %d %s, want 201 with first.txt", status, body)
	}
}

// The workspaceId is required, a positive integer, and checked before the
// body is read.
func TestUploadNeedsAWorkspaceID(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	file := formPart{field: "file", filename: "a.pdf", content: pdfFile}
	for _, tt := range []struct {
		query, message, field string
	}{
		{"", "Validation failed", "workspaceId"},
		{"workspaceId=0", "Validation failed", "workspaceId"},
		{"workspaceId=abc", "Invalid number in the request", ""},
	} {
		status, body := api.upload(t, editor, tt.query, file)
		wantFailure(t, "?"+tt.query, status, body, http.StatusBadRequest, tt.message, tt.field)
	}
}

// The type the part says it is does not count, only its first bytes.
func TestUploadIgnoresTheTypeTheClientSends(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	status, body := api.upload(t, editor, ws, formPart{field: "file", filename: "a.pdf", content: pngFile, contentType: "application/pdf"})
	wantFailure(t, "a PNG sent as application/pdf", status, body, http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD", "")
}

// The upload route's own limit replaces the router's 1 MB: a file of 1.5 MB
// gets in. A file over the largest (2 MB here) is 413 with the limit in MB,
// and a body over that and the room for the form is 413 too, before the file.
func TestUploadSizes(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	status, body := api.upload(t, editor, ws, formPart{field: "file", filename: "big.txt", content: strings.Repeat("a", 3<<19)})
	if status != http.StatusCreated {
		t.Errorf("a file of 1.5 MB: got %d %s, want 201", status, body)
	}
	status, body = api.upload(t, editor, ws, formPart{field: "file", filename: "huge.txt", content: strings.Repeat("a", testMaxBytes+1)})
	wantFailure(t, "a file of 2 MB and a byte", status, body, http.StatusRequestEntityTooLarge, "File is too large (max 2 MB)", "")
	status, body = api.upload(t, editor, ws,
		formPart{field: "notes", content: strings.Repeat("a", testMaxBytes+formOverhead)},
		formPart{field: "file", filename: "a.txt", content: "a"})
	wantFailure(t, "a body over the limit", status, body, http.StatusRequestEntityTooLarge, "Request body is too large", "")
	if left := filesOf(t, api.files, workspaceID); len(left) != 1 || len(repo.resources) != 1 {
		t.Errorf("the storage holds %v, and %d rows; want the 1.5 MB file alone, and its row", left, len(repo.resources))
	}
}

// A body that ends too early (the connection broke) is 400, in the file or
// after a field before it, and nothing is kept.
func TestUploadThatDoesNotFinish(t *testing.T) {
	file, fileType := form(t, formPart{field: "file", filename: "a.pdf", content: pdfFile + strings.Repeat("x", 4000)})
	field, fieldType := form(t, formPart{field: "title", content: "Cells"})
	for _, tt := range []struct {
		label, body, contentType string
	}{
		{"in the file", file[:len(file)/2], fileType},
		{"after a field", field[:strings.LastIndex(field, "\r\n--")], fieldType}, // no closing boundary
	} {
		api := newTestAPI(t, newFakeRepository())
		label := tt.label
		status, got := api.call(t, editor, http.MethodPost, "/resources/upload?"+ws, tt.contentType, strings.NewReader(tt.body))
		wantFailure(t, label, status, got, http.StatusBadRequest, "The upload did not finish: send the file again", "")
		if left := filesOf(t, api.files, workspaceID); len(left) != 0 {
			t.Errorf("%s: the storage holds %v, want nothing", label, left)
		}
	}
}

// The server reads a request for 300 ms at most here, and answers within 300
// ms. An upload gets uploadTimeout instead: its body comes in two halves, a
// second apart, and it still gets its 201. On a real server, as only that
// has deadlines.
func TestUploadGetsMoreTimeThanTheServer(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	srv := httptest.NewUnstartedServer(api.r)
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	body, contentType := form(t, formPart{field: "file", filename: "notes.txt", content: strings.Repeat("a", 10_000)})
	slow, w := io.Pipe()
	go func() {
		half := len(body) / 2
		_, _ = io.WriteString(w, body[:half])
		time.Sleep(time.Second)
		_, _ = io.WriteString(w, body[half:])
		_ = w.Close()
	}()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/resources/upload?"+ws, slow)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+api.token(t, editor))
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("the slow upload failed: %v", err)
	}
	defer res.Body.Close()
	if got, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusCreated {
		t.Errorf("the slow upload: got %d %s, want 201", res.StatusCode, got)
	}
}

// List answers the resources in the fields the frontend reads, [] for none,
// and Delete answers its message. A bad id or workspaceId is 400.
func TestListAndDelete(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	id := repo.add(workspaceID, "a.pdf", "100/a.pdf")

	status, body := api.call(t, member, http.MethodGet, "/resources?"+ws, "", nil)
	var list success[[]map[string]any]
	decode(t, body, &list)
	want := []string{"createdAt", "extractionStatus", "id", "mimeType", "originalName", "sizeBytes", "uploadedById", "workspaceId"}
	if status != http.StatusOK || len(list.Data) != 1 || !slices.Equal(slices.Sorted(maps.Keys(list.Data[0])), want) {
		t.Errorf("list: got %d %s, want one resource in the fields %v", status, body, want)
	}
	status, body = api.call(t, outsider, http.MethodGet, fmt.Sprintf("/resources?workspaceId=%d", otherWorkspaceID), "", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"data":[]`) {
		t.Errorf("an empty list: got %d %s, want data []", status, body)
	}
	status, body = api.call(t, member, http.MethodGet, "/resources", "", nil)
	wantFailure(t, "list without a workspaceId", status, body, http.StatusBadRequest, "Validation failed", "workspaceId")

	status, body = api.call(t, editor, http.MethodDelete, "/resources/abc", "", nil)
	wantFailure(t, "delete of a bad id", status, body, http.StatusBadRequest, "Invalid id", "")
	status, body = api.call(t, editor, http.MethodDelete, fmt.Sprintf("/resources/%d", id), "", nil)
	var deleted success[map[string]string]
	decode(t, body, &deleted)
	if status != http.StatusOK || deleted.Data["message"] != "Resource deleted" {
		t.Errorf("delete: got %d %s, want 200 Resource deleted", status, body)
	}
}

// No part of an upload reaches the log. Here the second part's header is
// broken: the multipart reader's own error quotes that line, so the request
// log gets a fixed cause instead.
func TestBrokenFormsLeaveNoBodyInTheLog(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	const secret = "SECRET-LINE-42"
	body := "--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nCells\r\n" +
		"--B\r\n" + secret + "\r\n\r\nmore\r\n--B--\r\n"
	status, got := api.call(t, editor, http.MethodPost, "/resources/upload?"+ws, "multipart/form-data; boundary=B", strings.NewReader(body))
	wantFailure(t, "a broken header", status, got, http.StatusBadRequest, "The upload did not finish: send the file again", "")
	if logs := api.logs.String(); strings.Contains(logs, secret) || !strings.Contains(logs, errBrokenForm.Error()) {
		t.Errorf("the log holds the body's line, or not the fixed cause: %s", logs)
	}
}

// Each kind of file through the whole handler: the type and the status come
// from the file's first bytes, and the file is on the disk under the
// workspace's folder, <root>/100/. A text file that is not UTF-8 is 415.
func TestUploadKinds(t *testing.T) {
	for _, tt := range []struct {
		name, content, mimeType, status string
	}{
		{"notes.pdf", pdfFile, "application/pdf", statusPending},
		{"cell.png", pngFile, "image/png", statusSkipped},
		{"CELL.JPG", jpegFile, "image/jpeg", statusSkipped},
		{"notes.txt", text, "text/plain", statusPending},
		{"notes.md", "# Cells\n", "text/plain", statusPending},
	} {
		repo := newFakeRepository()
		api := newTestAPI(t, repo)
		status, body := api.upload(t, editor, ws, formPart{field: "file", filename: tt.name, content: tt.content})
		var got success[ResourceResponse]
		decode(t, body, &got)
		if status != http.StatusCreated || got.Data.MimeType != tt.mimeType || got.Data.ExtractionStatus != tt.status {
			t.Errorf("%s: got %d %s, want 201, %s, %s", tt.name, status, body, tt.mimeType, tt.status)
			continue
		}
		key := repo.resources[got.Data.ID].key
		if !strings.HasPrefix(key, "100/") || readFile(t, api.files, key) != tt.content {
			t.Errorf("%s: the file is under %q, or holds other bytes; want 100/<uuid>, as uploaded", tt.name, key)
		}
	}

	api := newTestAPI(t, newFakeRepository())
	status, body := api.upload(t, editor, ws, formPart{field: "file", filename: "notes.txt", content: "caf\xe9 au lait"})
	wantFailure(t, "Latin-1 text", status, body, http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD", "")
}

// A file name with a path keeps only its last part, as originalName. The file
// itself is under a key the server made, inside the root.
func TestUploadKeepsOnlyTheFileName(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	status, body := api.upload(t, editor, ws, formPart{field: "file", filename: "../../etc/passwd.txt", content: text})
	var got success[ResourceResponse]
	decode(t, body, &got)
	if status != http.StatusCreated || got.Data.OriginalName != "passwd.txt" {
		t.Fatalf("got %d %s, want 201 with the name passwd.txt", status, body)
	}
	if left := filesOf(t, api.files, workspaceID); len(left) != 1 || !keyOf(".txt").MatchString(repo.resources[got.Data.ID].key) {
		t.Errorf("the storage holds %v under %q, want one file under 100/<uuid>.txt", left, repo.resources[got.Data.ID].key)
	}
}

// Every resource route needs a signed-in user: no token is 401.
func TestResourceRoutesNeedAToken(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	body, contentType := form(t, formPart{field: "file", filename: "a.pdf", content: pdfFile})
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/resources/upload?" + ws},
		{http.MethodGet, "/resources?" + ws},
		{http.MethodGet, "/resources/1/content"},
		{http.MethodDelete, "/resources/1"},
	} {
		req := httptest.NewRequest(r.method, r.path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		api.r.ServeHTTP(rec, req)
		wantFailure(t, r.method+" "+r.path, rec.Code, rec.Body.Bytes(), http.StatusUnauthorized, "Missing or invalid Authorization header", "")
	}
	if left := filesOf(t, api.files, workspaceID); len(left) != 0 {
		t.Errorf("the storage holds %v, want nothing", left)
	}
}
