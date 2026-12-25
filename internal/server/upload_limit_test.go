package server_test

import (
	"net/http"
	"testing"

	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// Thirty uploads an hour per user, with the real limiter (redis_rate on
// miniredis), in the real middleware order: the first 30 reach the handler,
// the 31st gets 429. The limit counts per user, and only on the upload route.
//
// The requests name the workspace "abc", so the handler refuses them (400)
// before anything reaches the database or the storage: the server needs no
// database (NoDatabase), and the test runs without TEST_DATABASE_URL too.
func TestUploadIsLimitedPerUser(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true, RateLimit: true})
	user42, user43 := srv.Token(t, 42), srv.Token(t, 43)
	const upload = "/api/v1/resources/upload?workspaceId=abc"

	for i := 1; i <= 30; i++ {
		if res := testutil.Do(t, srv, http.MethodPost, upload, user42, nil); res.Status != http.StatusBadRequest {
			t.Fatalf("upload %d: %v; want 400 from the handler", i, res)
		}
	}
	// The 31st gets 429. Another user's first upload, and a list by the same
	// user, still reach their handlers.
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, upload, user42, nil), http.StatusTooManyRequests)
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, upload, user43, nil), http.StatusBadRequest)
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/resources?workspaceId=abc", user42, nil), http.StatusBadRequest)
}
