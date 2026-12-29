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

	"github.com/jackc/pgx/v5/pgconn"
)

// What the database refuses becomes a 4xx with a short message: a value
// that is taken, a row that does not exist, data that does not fit. A NUL
// byte (\u0000) is valid JSON, but Postgres keeps none in text (22021) nor
// in jsonb (22P05): it is data that does not fit too. Any other database
// error is the server's: 500. The database's own text stays in Err, for
// the log and for Sentry.
func TestFromErrorPostgres(t *testing.T) {
	for _, tt := range []struct {
		code    string
		status  int
		message string
	}{
		{"23505", http.StatusConflict, "Resource already exists"},
		{"23503", http.StatusBadRequest, "Related resource does not exist"},
		{"23502", http.StatusBadRequest, "Invalid data"},
		{"22P02", http.StatusBadRequest, "Invalid data"},
		{"23514", http.StatusBadRequest, "Invalid data"},
		{"22021", http.StatusBadRequest, "Invalid data"}, // a NUL byte in text
		{"22P05", http.StatusBadRequest, "Invalid data"}, // a NUL byte in jsonb
		{"42P01", http.StatusInternalServerError, "Internal server error"},
	} {
		pgErr := &pgconn.PgError{Code: tt.code, Message: "the database's own text"}
		got := FromError(fmt.Errorf("create workspace: %w", pgErr))
		if got.Status != tt.status || got.Message != tt.message || !strings.Contains(got.Error(), "the database's own text") {
			t.Errorf("SQLSTATE %s: %d %q (%v), want %d %q, with the cause", tt.code, got.Status, got.Message, got, tt.status, tt.message)
		}
	}
}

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
