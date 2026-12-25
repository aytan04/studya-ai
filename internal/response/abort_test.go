package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Abort sends an AppError's RetryAfter as the Retry-After header, in whole
// seconds rounded up, so a client that waits that long gets in; an AppError
// without one sends no such header.
func TestAbortSendsRetryAfter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		retryAfter time.Duration
		want       string // "": no header
	}{
		{0, ""},
		{-time.Second, ""},
		{time.Millisecond, "1"},
		{1500 * time.Millisecond, "2"},
		{30 * time.Second, "30"},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/questions", nil)
		Abort(c, &AppError{Status: http.StatusServiceUnavailable, Message: "The AI is busy", RetryAfter: tt.retryAfter})

		if got := rec.Header().Get("Retry-After"); got != tt.want {
			t.Errorf("RetryAfter %v: Retry-After %q, want %q", tt.retryAfter, got, tt.want)
		}
		var f Failure
		if err := json.Unmarshal(rec.Body.Bytes(), &f); err != nil || rec.Code != http.StatusServiceUnavailable || f.Message != "The AI is busy" {
			t.Errorf("RetryAfter %v: got %d %s, want the 503 body", tt.retryAfter, rec.Code, rec.Body)
		}
	}
}
