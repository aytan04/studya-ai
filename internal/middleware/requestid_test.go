package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// The id is in the request's context too, where code without a gin.Context,
// like a service, finds it. It is the one sent back in X-Request-ID.
func TestRequestIDIsInTheRequestContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	r.GET("/", func(c *gin.Context) {
		c.String(http.StatusOK, response.RequestIDFrom(c.Request.Context()))
	})

	for name, sent := range map[string]string{"sent by a proxy": "proxy-id", "made here": ""} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if sent != "" {
				req.Header.Set("X-Request-ID", sent)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			header := rec.Header().Get("X-Request-ID")
			if got := rec.Body.String(); got == "" || got != header || (sent != "" && got != sent) {
				t.Errorf("the context holds %q and X-Request-ID is %q; sent %q", got, header, sent)
			}
		})
	}
}
