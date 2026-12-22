package httpx

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// Only a positive integer within int64, in decimal digits, is an id.
func TestParamID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		value string
		want  int64 // 0: 400 Invalid id
	}{
		{"1", 1},
		{"42", 42},
		{"007", 7},
		{"9223372036854775807", math.MaxInt64},
		{"", 0},
		{"abc", 0},
		{"0", 0},
		{"-1", 0},
		{"+1", 0},
		{"1.5", 0},
		{"1e3", 0},
		{" 1", 0},
		{"0x1F", 0},
		{"9223372036854775808", 0}, // one past int64
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Params = gin.Params{{Key: "id", Value: tt.value}}
		got, err := ParamID(c, "id")
		if tt.want != 0 {
			if err != nil || got != tt.want {
				t.Errorf("ParamID(%q) = %d, %v; want %d", tt.value, got, err, tt.want)
			}
			continue
		}
		if e := response.FromError(err); err == nil || e.Status != http.StatusBadRequest || e.Message != "Invalid id" {
			t.Errorf("ParamID(%q) = %d, %v; want 400 Invalid id", tt.value, got, err)
		}
	}
}
