package invite

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests send HTTP requests through the whole stack, to Postgres and
// back. Like queries_test.go, they run only when TEST_DATABASE_URL is set.

// The owner invites Ana, who has no account yet, and Bob, who has one. The
// workspace routes are mounted too, to show who can open the workspace.
func TestInvitesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(tx))
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspaceService := workspace.NewService(workspace.NewRepository(tx), files, nil, slog.New(slog.DiscardHandler))
	workspace.RegisterRoutes(api.r, workspace.NewHandler(workspaceService), api.signedIn)

	ownerEmail := randomEmail()
	owner := newUser(t, q, ownerEmail)
	ws := newWorkspace(t, q, owner)
	path := fmt.Sprintf("/workspaces/%d", ws)
	invite := func(label string, userID int64, email string, role workspace.Role, want int) []byte {
		t.Helper()
		body := `{"email":"` + email + `","role":"` + string(role) + `"}`
		return api.expect(t, label, userID, http.MethodPost, path+"/invites", body, want)
	}
	accept := func(label string, userID int64, token string, want int) []byte {
		t.Helper()
		return api.expect(t, label, userID, http.MethodPost, "/invites/accept", `{"token":"`+token+`"}`, want)
	}

	// Ana has no account: she gets a link, and the table keeps only the hash
	// of its token.
	anaEmail := randomEmail()
	var invited success[InviteResponse]
	decode(t, invite("the owner invites Ana", owner, strings.ToUpper(anaEmail), workspace.RoleEditor, http.StatusCreated), &invited)
	if invited.Data.Status != StatusInvited || invited.Data.Email != anaEmail || invited.Data.ExpiresAt == nil {
		t.Fatalf("the owner invites Ana: got %+v, want invited, with an expiry", invited.Data)
	}
	token := tokenIn(t, api.mailer.sent[len(api.mailer.sent)-1])
	var stored string
	if err := tx.QueryRow(ctx, "SELECT token_hash FROM workspace_invites WHERE workspace_id = $1 AND email = $2", ws, anaEmail).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != hashSecret(token) {
		t.Errorf("token_hash is %q, want the hash of the token in the link", stored)
	}

	// Bob has an account: he is a member at once. One email tells him, and an
	// accepted invite with no token records it. He cannot be invited again.
	bobEmail := randomEmail()
	bob := newUser(t, q, bobEmail)
	var added success[InviteResponse]
	decode(t, invite("the owner invites Bob", owner, bobEmail, workspace.RoleMember, http.StatusCreated), &added)
	if added.Data.Status != StatusAdded || added.Data.ExpiresAt != nil {
		t.Errorf("the owner invites Bob: got %+v, want added, with no expiry", added.Data)
	}
	if n := len(api.mailer.sent); n != 2 || api.mailer.sent[1].ToEmail != bobEmail {
		t.Errorf("sent %d emails, want a second one, to Bob", n)
	}
	var records int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_invites
		WHERE workspace_id = $1 AND email = $2 AND status = 'accepted' AND accepted_by_id = $3 AND token_hash IS NULL`,
		ws, bobEmail, bob).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if records != 1 {
		t.Errorf("%d accepted invites record Bob, want 1", records)
	}
	api.expect(t, "Bob opens the workspace", bob, http.MethodGet, path+"/overview", "", http.StatusOK)
	wantFailure(t, "again", invite("the owner invites Bob again", owner, bobEmail, workspace.RoleMember, http.StatusConflict), "User is already a member", "")
	if n := len(api.mailer.sent); n != 2 {
		t.Errorf("sent %d emails, want no third one", n)
	}
	wantFailure(t, "self", invite("the owner invites themselves", owner, ownerEmail, workspace.RoleMember, http.StatusBadRequest), "You cannot invite yourself", "")
	invite("member Bob invites", bob, randomEmail(), workspace.RoleMember, http.StatusForbidden)

	// Bob cannot take Ana's place with her link: his email is not hers.
	wantFailure(t, "Bob", accept("Bob accepts Ana's invite", bob, token, http.StatusForbidden), msgOtherEmail, "")

	// Ana signs up, her email in capitals this time, and accepts: she is an
	// editor now, and can open the workspace. The link works once.
	ana := newUser(t, q, strings.ToUpper(anaEmail))
	api.expect(t, "Ana opens the workspace before she accepts", ana, http.MethodGet, path+"/overview", "", http.StatusNotFound)
	var accepted success[AcceptResponse]
	decode(t, accept("Ana accepts", ana, token, http.StatusOK), &accepted)
	if accepted.Data.WorkspaceID != ws || accepted.Data.Role != workspace.RoleEditor {
		t.Errorf("Ana accepts: got %+v, want workspace %d as an editor", accepted.Data, ws)
	}
	api.expect(t, "Ana opens the workspace", ana, http.MethodGet, path+"/overview", "", http.StatusOK)
	wantFailure(t, "again", accept("Ana accepts again", ana, token, http.StatusBadRequest), msgInvalidInvite, "")

	var status string
	var acceptedBy *int64
	if err := tx.QueryRow(ctx, "SELECT status, accepted_by_id FROM workspace_invites WHERE token_hash = $1", stored).Scan(&status, &acceptedBy); err != nil {
		t.Fatal(err)
	}
	if status != "accepted" || acceptedBy == nil || *acceptedBy != ana {
		t.Errorf("the invite is %s, accepted by %v; want accepted by Ana (%d)", status, acceptedBy, ana)
	}
}

// A second invite to the same email, in other letter case and with another
// role, leaves one pending invite with a new token: the old link gets 400,
// the new one works, with the new role. The table holds hashes only: SHA-256
// in hex, never a token from a link.
func TestInviteAgainWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(tx))
	owner := newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)
	email := randomEmail()
	invite := func(label, email string, role workspace.Role) string {
		t.Helper()
		body := `{"email":"` + email + `","role":"` + string(role) + `"}`
		api.expect(t, label, owner, http.MethodPost, fmt.Sprintf("/workspaces/%d/invites", ws), body, http.StatusCreated)
		return tokenIn(t, api.mailer.sent[len(api.mailer.sent)-1])
	}

	first := invite("the first invite", email, workspace.RoleMember)
	second := invite("the second invite", strings.ToUpper(email), workspace.RoleEditor)
	if first == second {
		t.Fatal("the second invite has the same token")
	}
	var pending int
	var stored string
	err := tx.QueryRow(ctx, `SELECT count(*), max(token_hash) FROM workspace_invites
		WHERE workspace_id = $1 AND lower(email) = $2 AND status = 'pending'`, ws, email).Scan(&pending, &stored)
	if err != nil {
		t.Fatal(err)
	}
	if pending != 1 || stored != hashSecret(second) {
		t.Errorf("got %d pending invites, token_hash %q; want one, with the hash of the second token", pending, stored)
	}
	if len(stored) != 64 || strings.Trim(stored, "0123456789abcdef") != "" {
		t.Errorf("token_hash %q is not SHA-256 in hex", stored)
	}
	var raw int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM workspace_invites WHERE token_hash IN ($1, $2)", first, second).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != 0 {
		t.Errorf("%d invites hold a token from a link, want none", raw)
	}

	ana := newUser(t, q, email)
	accept := func(label, token string, want int) []byte {
		t.Helper()
		return api.expect(t, label, ana, http.MethodPost, "/invites/accept", `{"token":"`+token+`"}`, want)
	}
	wantFailure(t, "the old link", accept("the old link", first, http.StatusBadRequest), msgInvalidInvite, "")
	var accepted success[AcceptResponse]
	decode(t, accept("the new link", second, http.StatusOK), &accepted)
	if accepted.Data.Role != workspace.RoleEditor {
		t.Errorf("the new link: got the role %q, want editor, the second invite's", accepted.Data.Role)
	}
}

// The other ways an accept can go. An account with another email gets 403, a
// garbage token and an expired invite get 400, and none of the three changes
// anything. A member already gets 200, keeps their role, and still has one
// row.
func TestAcceptCasesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(tx))
	owner := newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)
	anaEmail, carlEmail := randomEmail(), randomEmail()
	api.expect(t, "the owner invites Ana", owner, http.MethodPost, fmt.Sprintf("/workspaces/%d/invites", ws),
		`{"email":"`+anaEmail+`","role":"editor"}`, http.StatusCreated)
	token := tokenIn(t, api.mailer.sent[0])
	ana, carl := newUser(t, q, anaEmail), newUser(t, q, carlEmail)

	accept := func(label string, userID int64, token string, want int) []byte {
		t.Helper()
		return api.expect(t, label, userID, http.MethodPost, "/invites/accept", `{"token":"`+token+`"}`, want)
	}
	// unchanged fails the test unless Ana's invite is still pending, and
	// neither Ana nor Carl is a member.
	unchanged := func(label string) {
		t.Helper()
		var status string
		if err := tx.QueryRow(ctx, "SELECT status FROM workspace_invites WHERE token_hash = $1", hashSecret(token)).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "pending" || countMembers(t, tx, ws, ana) != 0 || countMembers(t, tx, ws, carl) != 0 {
			t.Errorf("%s: the invite is %s, or someone became a member; want nothing changed", label, status)
		}
	}

	wantFailure(t, "Carl", accept("Carl accepts Ana's invite", carl, token, http.StatusForbidden), msgOtherEmail, "")
	unchanged("after Carl")
	wantFailure(t, "garbage", accept("a garbage token", ana, "garbage", http.StatusBadRequest), msgInvalidInvite, "")
	unchanged("after the garbage token")
	if _, err := tx.Exec(ctx, "UPDATE workspace_invites SET expires_at = now() - interval '1 minute' WHERE token_hash = $1", hashSecret(token)); err != nil {
		t.Fatal(err)
	}
	wantFailure(t, "expired", accept("Ana accepts too late", ana, token, http.StatusBadRequest), msgInvalidInvite, "")
	unchanged("after the expired invite")

	// Carl is a member already, and has a pending invite as an editor. The API
	// would add an account at once, so the test makes the invite itself.
	joinAs(t, q, ws, carl, workspace.RoleMember)
	secret, hash := newSecret()
	p := pendingParams(ws, owner, carlEmail, workspace.RoleEditor)
	p.TokenHash = hash
	upsert(t, q, p)
	var kept success[AcceptResponse]
	decode(t, accept("member Carl accepts", carl, secret, http.StatusOK), &kept)
	if kept.Data.WorkspaceID != ws || kept.Data.Role != workspace.RoleMember {
		t.Errorf("member Carl accepts: got %+v, want workspace %d, as a member still", kept.Data, ws)
	}
	if n := countMembers(t, tx, ws, carl); n != 1 {
		t.Errorf("Carl has %d member rows, want 1", n)
	}
}

// Ten requests with the same link at the same moment, through the whole
// stack: exactly one gets in (200), the other nine get 400, and there is one
// member row. It runs on the pool, so that each request has a session of its
// own. TestTwoAcceptsAtOnceWithPostgres shows that the second request really
// waits for the lock.
func TestManyAcceptsAtOnceWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	owner, _ := committedUser(t, pool)
	ana, email := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	secret, hash := newSecret()
	p := pendingParams(ws, owner, email, workspace.RoleMember)
	p.TokenHash = hash
	upsert(t, q, p)
	api := newTestAPI(t, NewRepository(pool))
	pair, err := api.tokens.Issue(ana)
	if err != nil {
		t.Fatal(err)
	}

	const requests = 10
	start := make(chan struct{})
	codes := make(chan int, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPost, "/invites/accept", strings.NewReader(`{"token":"`+secret+`"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
			rec := httptest.NewRecorder()
			<-start // every request waits here, and then they all go at once
			api.r.ServeHTTP(rec, req)
			codes <- rec.Code
		})
	}
	close(start)
	wg.Wait()
	close(codes)

	got := map[int]int{} // status → how many requests got it
	for code := range codes {
		got[code]++
	}
	if got[http.StatusOK] != 1 || got[http.StatusBadRequest] != requests-1 {
		t.Errorf("got the statuses %v, want one 200 and %d times 400", got, requests-1)
	}
	if n := countMembers(t, pool, ws, ana); n != 1 {
		t.Errorf("%d member rows, want 1", n)
	}
}
