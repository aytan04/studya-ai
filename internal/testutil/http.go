package testutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/response"
)

// Result is one answer of a router: its status, headers and body, and the
// fields of the JSON envelope that every route answers with, {success, data}
// or {success, message, errors}. A body that is no envelope, such as a PDF,
// leaves those fields empty.
type Result struct {
	Method, Path string // the request, for the messages of failed checks
	Status       int
	Header       http.Header
	Body         []byte

	Success bool
	Data    json.RawMessage // still JSON: Data decodes it
	Message string
	Errors  []response.FieldError
}

// String is how a failed check shows the answer: the request, the status,
// and the start of the body.
func (r Result) String() string {
	const most = 500 // runes of the body
	more := ""
	if utf8.RuneCount(r.Body) > most {
		more = "…"
	}
	return fmt.Sprintf("%s %s: %d %.*s%s", r.Method, r.Path, r.Status, most, r.Body, more)
}

// Do sends a request to h, as a client would, and returns the answer. h is
// any router: the real one (servertest), or a package's own small one. The
// path is the whole path that h routes ("/api/v1/workspaces" on the real
// router). A token other than "" goes in the Authorization header. body is
// the JSON body: nil sends none; a string or a []byte is sent as it is, so a
// test can send broken JSON; any other value is encoded with encoding/json.
// For another kind of body (a multipart form) or more headers, build the
// request and call Send.
func Do(t testing.TB, h http.Handler, method, path, token string, body any) Result {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	case []byte:
		r = bytes.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatalf("testutil.Do: encode the body of %s %s: %v", method, path, err)
		}
		r = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return Send(t, h, req)
}

// Send sends req to h and returns the answer, with its envelope decoded.
func Send(t testing.TB, h http.Handler, req *http.Request) Result {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := Result{
		Method: req.Method,
		Path:   req.URL.RequestURI(),
		Status: rec.Code,
		Header: rec.Result().Header,
		Body:   rec.Body.Bytes(),
	}
	var envelope struct {
		Success bool                  `json:"success"`
		Data    json.RawMessage       `json:"data"`
		Message string                `json:"message"`
		Errors  []response.FieldError `json:"errors"`
	}
	if json.Unmarshal(res.Body, &envelope) == nil {
		res.Success, res.Data, res.Message, res.Errors = envelope.Success, envelope.Data, envelope.Message, envelope.Errors
	}
	return res
}

// The checks below stop the test when they fail (t.Fatalf), so call them
// only in the test's own goroutine. In a goroutine that the test started,
// read the Result's fields and report with t.Errorf. Each returns res, so a
// call can go inside another:
//
//	ws := testutil.Data[workspace.WorkspaceResponse](t, testutil.MustStatus(t, res, http.StatusCreated))

// MustOK stops the test unless res is a success: a 2xx status, and
// "success": true.
func MustOK(t testing.TB, res Result) Result {
	t.Helper()
	if res.Status < 200 || res.Status > 299 || !res.Success {
		t.Fatalf("%s; want a success", res)
	}
	return res
}

// MustStatus stops the test unless res has the status want.
func MustStatus(t testing.TB, res Result, want int) Result {
	t.Helper()
	if res.Status != want {
		t.Fatalf("%s; want %d", res, want)
	}
	return res
}

// MustFail stops the test unless res is the error that the API answers
// with this status and this message.
func MustFail(t testing.TB, res Result, status int, message string) Result {
	t.Helper()
	if res.Status != status || res.Success || res.Message != message {
		t.Fatalf("%s; want %d %q", res, status, message)
	}
	return res
}

// Data decodes the data of res into a T, and stops the test if it cannot.
// T is the type in brackets: testutil.Data[workspace.WorkspaceResponse](t, res).
func Data[T any](t testing.TB, res Result) T {
	t.Helper()
	var v T
	if len(res.Data) == 0 {
		t.Fatalf("%s; want data", res)
	}
	if err := json.Unmarshal(res.Data, &v); err != nil {
		t.Fatalf("%s; cannot decode its data into a %T: %v", res, v, err)
	}
	return v
}
