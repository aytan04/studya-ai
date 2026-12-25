package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// On a real server whose WriteTimeout is shorter than a handler takes, the
// handler's answer is lost; behind WriteDeadline it arrives. (The server's
// WriteTimeout does not stop the handler: it only breaks its answer.)
func TestWriteDeadlineOutlastsTheServersWriteTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// The handler must start before the server's deadline (200ms), or
	// WriteDeadline cannot move it any more: 200ms leaves room for a busy
	// machine.
	slow := func(c *gin.Context) {
		time.Sleep(600 * time.Millisecond)
		c.String(http.StatusOK, "the late answer")
	}
	r := gin.New()
	r.GET("/plain", slow)
	r.GET("/longer", WriteDeadline(5*time.Second), slow)

	srv := httptest.NewUnstartedServer(r)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()
	// One connection per request, so no request runs on a connection that an
	// earlier one broke.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(path string) (string, error) {
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}

	if body, err := get("/plain"); err == nil {
		t.Errorf("without WriteDeadline: %q; want the answer lost to the server's WriteTimeout", body)
	}
	if body, err := get("/longer"); err != nil || body != "the late answer" {
		t.Errorf("with WriteDeadline: %q, %v; want the answer", body, err)
	}
}
