package response

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The error a handler gets for a body over middleware.BodyLimit: the JSON
// decoder hands up the *http.MaxBytesError of the reader BodyLimit put there.
func TestFromErrorBodyTooLarge(t *testing.T) {
	body := `{"name":"` + strings.Repeat("a", 64) + `"}`
	limited := http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(body)), 16)
	var v map[string]any
	decodeErr := json.NewDecoder(limited).Decode(&v)

	for _, err := range []error{decodeErr, fmt.Errorf("bind: %w", decodeErr)} {
		got := FromError(err)
		if got.Status != http.StatusRequestEntityTooLarge || got.Message != "Request body is too large" {
			t.Errorf("FromError(%v) = %d %q, want 413 Request body is too large", err, got.Status, got.Message)
		}
	}
}

// The error gin's query and form binding hands up for a value that is not a
// number, like ?workspaceId=abc or one too large for an int64: strconv's, as
// it is. The client gets 400, not 500.
func TestFromErrorBadNumber(t *testing.T) {
	_, notNumber := strconv.ParseInt("abc", 10, 64)
	_, tooLarge := strconv.ParseInt("99999999999999999999", 10, 64)
	for _, err := range []error{notNumber, tooLarge, fmt.Errorf("bind: %w", notNumber)} {
		if got := FromError(err); got.Status != http.StatusBadRequest || got.Message != "Invalid number in the request" {
			t.Errorf("FromError(%v) = %d %q, want 400 Invalid number in the request", err, got.Status, got.Message)
		}
	}
}

// A field is named by its json tag, and, in a struct for a query or a form,
// by its form tag. "-" names none.
func TestJSONFieldName(t *testing.T) {
	type request struct {
		Email       string `json:"email,omitempty"`
		WorkspaceID int64  `form:"workspaceId"`
		Both        string `json:"both" form:"other"`
		Hidden      string `json:"-"`
		Untagged    string
	}
	want := map[string]string{"Email": "email", "WorkspaceID": "workspaceId", "Both": "both", "Hidden": "", "Untagged": ""}
	typ := reflect.TypeFor[request]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if got := jsonFieldName(f); got != want[f.Name] {
			t.Errorf("jsonFieldName(%s) = %q, want %q", f.Name, got, want[f.Name])
		}
	}
}
