package server_test

import (
	"net/http"
	"testing"

	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// Twenty invites an hour per user, with the real limiter (redis_rate on
// miniredis), in the real middleware order: the first 20 reach the handler,
// the 21st gets 429. The limit counts per user, and only on the invite route.
//
// The requests name the workspace "abc", so the handler refuses them (400
// Invalid id) before anything reaches the database: the server needs none
// (NoDatabase), and the test runs without TEST_DATABASE_URL too.
func TestInviteIsLimitedPerUser(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true, RateLimit: true})
	user42, user43 := srv.Token(t, 42), srv.Token(t, 43)
	const invites, body = "/api/v1/workspaces/abc/invites", `{"email":"ana@example.com","role":"member"}`

	for i := 1; i <= 20; i++ {
		if res := testutil.Do(t, srv, http.MethodPost, invites, user42, body); res.Status != http.StatusBadRequest || res.Message != "Invalid id" {
			t.Fatalf("invite %d: %v; want 400 Invalid id from the handler", i, res)
		}
	}
	// The 21st gets 429. Another user's first invite, and an accept by the
	// same user, still reach their handlers.
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, invites, user42, body), http.StatusTooManyRequests)
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, invites, user43, body), http.StatusBadRequest, "Invalid id")
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/invites/accept", user42, `{}`), http.StatusBadRequest)
}
