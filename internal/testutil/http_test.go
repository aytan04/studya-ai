package testutil

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/response"
)

// fakeT is a testing.TB for the tests of the helpers themselves. Fatal,
// Fatalf and Skip record what they were told, and then stop the goroutine,
// as the real ones do. Every other method is the real test's.
type fakeT struct {
	testing.TB
	failed, skipped bool
	message         string
}

func (f *fakeT) Helper() {}

func (f *fakeT) Fatal(args ...any) {
	f.failed, f.message = true, fmt.Sprint(args...)
	runtime.Goexit()
}

func (f *fakeT) Fatalf(format string, args ...any) {
	f.failed, f.message = true, fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (f *fakeT) Skip(args ...any) {
	f.skipped, f.message = true, fmt.Sprint(args...)
	runtime.Goexit()
}

// try runs fn with a fakeT in a goroutine of its own, as the testing
// package runs a test, and returns the fakeT once fn has returned or
// stopped.
func try(t *testing.T, fn func(tb testing.TB)) *fakeT {
	t.Helper()
	f := &fakeT{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(f)
	}()
	<-done
	return f
}

// echo answers every request with 201 and a success whose data tells what
// the request held.
var echo = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": sent{
		Method: r.Method, Path: r.URL.RequestURI(), Auth: r.Header.Get("Authorization"),
		Type: r.Header.Get("Content-Type"), Body: string(body),
	}})
})

// sent is what echo tells about a request.
type sent struct{ Method, Path, Auth, Type, Body string }

// Do sends the method, the whole path, the token and the body, as JSON when
// there is one, and reads the answer's envelope.
func TestDoSendsTheRequest(t *testing.T) {
	const path = "/api/v1/things?page=2"
	for _, tt := range []struct {
		label string
		token string
		body  any
		want  sent
	}{
		{"no token, no body", "", nil, sent{http.MethodPost, path, "", "", ""}},
		{"a token, and a string sent as it is", "abc", `{"name":`, sent{http.MethodPost, path, "Bearer abc", "application/json", `{"name":`}},
		{"bytes sent as they are", "", []byte(`[1,2]`), sent{http.MethodPost, path, "", "application/json", `[1,2]`}},
		{"a value, encoded", "", map[string]int{"count": 2}, sent{http.MethodPost, path, "", "application/json", `{"count":2}`}},
	} {
		res := Do(t, echo, http.MethodPost, path, tt.token, tt.body)
		if got := Data[sent](t, res); got != tt.want {
			t.Errorf("%s: the handler got %+v, want %+v", tt.label, got, tt.want)
		}
		if res.Method != http.MethodPost || res.Path != path || res.Status != http.StatusCreated || !res.Success ||
			res.Header.Get("Content-Type") != "application/json" || res.Message != "" {
			t.Errorf("%s: got %v", tt.label, res)
		}
	}
}

// A body that encoding/json cannot encode stops the test, naming the
// request.
func TestDoFailsOnABodyItCannotEncode(t *testing.T) {
	f := try(t, func(tb testing.TB) { Do(tb, echo, http.MethodPost, "/things", "", make(chan int)) })
	if !f.failed || !strings.Contains(f.message, "encode the body of POST /things") {
		t.Errorf("failed %v with %q; want a failure that names the request", f.failed, f.message)
	}
}

// An error body fills Message and Errors, and leaves Data empty.
func TestSendReadsAFailure(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"success":false,"statusCode":400,"message":"Validation failed",`+
			`"errors":[{"field":"name","message":"name is required"}],"path":"/things"}`)
	})
	res := Do(t, h, http.MethodPost, "/things", "", `{}`)
	if res.Status != http.StatusBadRequest || res.Success || res.Message != "Validation failed" || res.Data != nil ||
		len(res.Errors) != 1 || res.Errors[0] != (response.FieldError{Field: "name", Message: "name is required"}) {
		t.Errorf("got %+v", res)
	}
}

// A body that is no envelope, such as a PDF, is kept, and the envelope's
// fields stay empty.
func TestSendKeepsABodyThatIsNoEnvelope(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(w, "%PDF-1.7 not JSON")
	})
	res := Do(t, h, http.MethodGet, "/export.pdf", "", nil)
	if res.Status != http.StatusOK || string(res.Body) != "%PDF-1.7 not JSON" || res.Success || res.Data != nil || res.Message != "" {
		t.Errorf("got %+v", res)
	}
}

// Each check passes the answers it is for, and stops the test on any other,
// with a message that shows the request and the answer.
func TestChecks(t *testing.T) {
	ok := Result{Method: http.MethodGet, Path: "/things/7", Status: http.StatusOK, Success: true,
		Data: json.RawMessage(`{"id":7}`), Body: []byte(`{"success":true,"data":{"id":7}}`)}
	created := ok
	created.Status = http.StatusCreated
	refused := Result{Method: http.MethodPatch, Path: "/things/7", Status: http.StatusNotFound, Message: "Thing not found",
		Body: []byte(`{"success":false,"message":"Thing not found"}`)}
	pdf := Result{Method: http.MethodGet, Path: "/things.pdf", Status: http.StatusOK, Body: []byte("%PDF-1.7")}
	type thing struct{ ID int64 }

	for _, tt := range []struct {
		label string
		check func(tb testing.TB)
		fails bool
		says  string // a part of the failure's message
	}{
		{"MustOK, a 200", func(tb testing.TB) { MustOK(tb, ok) }, false, ""},
		{"MustOK, a 201", func(tb testing.TB) { MustOK(tb, created) }, false, ""},
		{"MustOK, a 404", func(tb testing.TB) { MustOK(tb, refused) }, true, `PATCH /things/7: 404 {"success":false`},
		{"MustOK, a 200 that is no envelope", func(tb testing.TB) { MustOK(tb, pdf) }, true, "want a success"},
		{"MustStatus, the status", func(tb testing.TB) { MustStatus(tb, refused, http.StatusNotFound) }, false, ""},
		{"MustStatus, another status", func(tb testing.TB) { MustStatus(tb, refused, http.StatusForbidden) }, true, "; want 403"},
		{"MustFail, the error", func(tb testing.TB) { MustFail(tb, refused, http.StatusNotFound, "Thing not found") }, false, ""},
		{"MustFail, another message", func(tb testing.TB) { MustFail(tb, refused, http.StatusNotFound, "Other not found") }, true, `want 404 "Other not found"`},
		{"MustFail, another status", func(tb testing.TB) { MustFail(tb, refused, http.StatusForbidden, "Thing not found") }, true, `want 403`},
		{"MustFail, a success", func(tb testing.TB) { MustFail(tb, ok, http.StatusOK, "") }, true, `want 200 ""`},
		{"Data, a success", func(tb testing.TB) { Data[thing](tb, ok) }, false, ""},
		{"Data, an error", func(tb testing.TB) { Data[thing](tb, refused) }, true, "want data"},
		{"Data, the wrong type", func(tb testing.TB) { Data[[]string](tb, ok) }, true, "cannot decode its data into a []string"},
	} {
		f := try(t, tt.check)
		if f.failed != tt.fails || !strings.Contains(f.message, tt.says) {
			t.Errorf("%s: failed %v with %q; want failed %v with %q", tt.label, f.failed, f.message, tt.fails, tt.says)
		}
	}

	// Each check returns the answer, and Data what it decoded.
	if got := MustStatus(t, MustFail(t, MustStatus(t, refused, http.StatusNotFound), http.StatusNotFound, "Thing not found"), http.StatusNotFound); got.Message != "Thing not found" {
		t.Errorf("the checks returned %v, want the answer they got", got)
	}
	if got := Data[thing](t, MustOK(t, ok)); got.ID != 7 {
		t.Errorf("Data: got %+v, want the id 7", got)
	}
}

// A failure shows at most 500 characters of the body.
func TestResultStringCutsALongBody(t *testing.T) {
	long := Result{Method: http.MethodGet, Path: "/x", Status: http.StatusOK, Body: []byte(strings.Repeat("ə", 600))}
	if got, want := long.String(), "GET /x: 200 "+strings.Repeat("ə", 500)+"…"; got != want {
		t.Errorf("got %q, want 500 characters and …", got)
	}
	short := Result{Method: http.MethodGet, Path: "/x", Status: http.StatusOK, Body: []byte("ok")}
	if got := short.String(); got != "GET /x: 200 ok" {
		t.Errorf("got %q, want the whole body", got)
	}
}
