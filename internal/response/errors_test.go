package response

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
