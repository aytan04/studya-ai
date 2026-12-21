package middleware

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

func TestBodyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bindJSON := func(c *gin.Context) {
		var v map[string]any
		if err := c.ShouldBindJSON(&v); err != nil {
			response.Error(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
	readUpload := func(c *gin.Context) {
		if _, err := c.FormFile("file"); err != nil {
			response.Error(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
	r := gin.New()
	r.Use(ErrorHandler(), BodyLimit(DefaultBodyLimit))
	r.POST("/json", bindJSON)
	r.POST("/upload", BodyLimit(10<<20), readUpload) // an upload route (Day 10) puts its own limit on
	r.POST("/upload-without-own-limit", readUpload)

	upload, uploadType := multipartFile(t, 2<<20)
	tests := []struct {
		name, path, contentType, body string
		want                          int
	}{
		{"10 KB of JSON", "/json", "application/json", jsonOf(10 << 10), http.StatusNoContent},
		{"2 MB of JSON", "/json", "application/json", jsonOf(2 << 20), http.StatusRequestEntityTooLarge},
		// ShouldBindJSON reads the body all the same, so the label must not get
		// it past the limit.
		{"2 MB of JSON labelled multipart", "/json", "multipart/form-data; boundary=x", jsonOf(2 << 20), http.StatusRequestEntityTooLarge},
		{"a 2 MB upload, where the route allows 10 MB", "/upload", uploadType, upload, http.StatusNoContent},
		{"a 2 MB upload, where the route sets no limit", "/upload-without-own-limit", uploadType, upload, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", tt.contentType)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tt.want {
				t.Errorf("got status %d, want %d: %.200s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

// jsonOf is a JSON object of a little over n bytes.
func jsonOf(n int) string {
	return `{"a":"` + strings.Repeat("b", n) + `"}`
}

// multipartFile is a form holding one file of n bytes, and its Content-Type.
func multipartFile(t *testing.T, n int) (body, contentType string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", "notes.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("x"), n)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), w.FormDataContentType()
}
