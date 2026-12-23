package invite

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/invites.sql on a real, migrated
// database (repository_test.go checks the repository on it). They run only
// when TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).

// testPool connects to the test database, or skips the test without one.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	pool, err := database.NewPostgres(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// testTx returns a transaction that is rolled back when the test ends, so the
// test leaves no data behind.
func testTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testPool(t).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// randomEmail cannot clash with a real account the database may hold.
func randomEmail() string {
	return "integration-" + strings.ToLower(rand.Text()) + "@example.com"
}

// newUser creates a user with email, and returns their id.
func newUser(t *testing.T, q *db.Queries, email string) int64 {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{Email: email, Name: "Test user"})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// committedUser creates a user for a test that commits for real (on
// testPool), and deletes them when the test ends, which deletes their
// workspaces, and all in them, too. It returns the id and the email.
func committedUser(t *testing.T, pool *pgxpool.Pool) (int64, string) {
	t.Helper()
	email := randomEmail()
	id := newUser(t, db.New(pool), email)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	return id, email
}

// newWorkspace creates a workspace owned by ownerID, who is its first member.
func newWorkspace(t *testing.T, q *db.Queries, ownerID int64) int64 {
	t.Helper()
	ctx := context.Background()
	ws, err := q.CreateWorkspace(ctx, db.CreateWorkspaceParams{Name: "Biology", OwnerID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.AddMember(ctx, db.AddMemberParams{WorkspaceID: ws.ID, UserID: ownerID, Role: string(workspace.RoleOwner)}); err != nil {
		t.Fatal(err)
	}
	return ws.ID
}

// pendingParams invites email to the workspace as role, with a new token that
// expires in a week. The expiry is in whole microseconds, as Postgres keeps
// it, so a test can compare it with the stored one.
func pendingParams(workspaceID, invitedByID int64, email string, role workspace.Role) db.UpsertPendingInviteParams {
	_, hash := newSecret()
	return db.UpsertPendingInviteParams{
		WorkspaceID: workspaceID,
		Email:       email,
		Role:        string(role),
		InvitedByID: invitedByID,
		TokenHash:   hash,
		ExpiresAt:   time.Now().Add(inviteTTL).Truncate(time.Microsecond),
	}
}

// upsert runs UpsertPendingInvite, and fails the test on an error.
func upsert(t *testing.T, q *db.Queries, p db.UpsertPendingInviteParams) db.WorkspaceInvite {
	t.Helper()
	inv, err := q.UpsertPendingInvite(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// statusOf reads the invite's status straight from the table.
func statusOf(t *testing.T, conn db.DBTX, inviteID int64) string {
	t.Helper()
	var status string
	if err := conn.QueryRow(context.Background(), "SELECT status FROM workspace_invites WHERE id = $1", inviteID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

// UpsertPendingInvite makes a pending invite, and a second one to the same
// email in any letter case changes that invite: same id, new token, expiry
// and role. Another workspace, or an invite no longer pending, does not count.
func TestUpsertPendingInviteWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	owner := newUser(t, q, randomEmail())
	ws, other := newWorkspace(t, q, owner), newWorkspace(t, q, owner)
	email := randomEmail()

	p := pendingParams(ws, owner, email, workspace.RoleMember)
	first := upsert(t, q, p)
	if first.Status != "pending" || first.Email != email || first.Role != "member" || first.InvitedByID != owner ||
		*first.TokenHash != p.TokenHash || !first.ExpiresAt.Equal(p.ExpiresAt) || first.AcceptedByID != nil {
		t.Errorf("got %+v, want a pending invite as asked", first)
	}

	again := pendingParams(ws, owner, strings.ToUpper(email), workspace.RoleEditor)
	second := upsert(t, q, again)
	if second.ID != first.ID || second.Email != email || second.Role != "editor" ||
		*second.TokenHash != again.TokenHash || !second.ExpiresAt.Equal(again.ExpiresAt) {
		t.Errorf("got %+v, want invite %d with the new token, expiry and role", second, first.ID)
	}

	if elsewhere := upsert(t, q, pendingParams(other, owner, email, workspace.RoleMember)); elsewhere.ID == first.ID {
		t.Error("an invite to another workspace changed this one")
	}
	if n, err := q.MarkInviteAccepted(context.Background(), db.MarkInviteAcceptedParams{ID: first.ID, AcceptedByID: owner}); err != nil || n != 1 {
		t.Fatalf("MarkInviteAccepted: %d rows, %v", n, err)
	}
	if fresh := upsert(t, q, pendingParams(ws, owner, email, workspace.RoleMember)); fresh.ID == first.ID || fresh.Status != "pending" {
		t.Errorf("after the accept, got %+v, want a new pending invite", fresh)
	}
}

// RevokePendingInvite revokes the email's pending invite to the workspace, in
// any letter case, and no other invite: not the email's accepted one, kept as
// history, nor a pending one to another workspace or of another email.
func TestRevokePendingInviteWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, bob := newUser(t, q, randomEmail()), newUser(t, q, randomEmail())
	ws, other := newWorkspace(t, q, owner), newWorkspace(t, q, owner)
	email := randomEmail()
	history, err := q.CreateAcceptedInvite(ctx, db.CreateAcceptedInviteParams{
		WorkspaceID: ws, Email: email, Role: "member", InvitedByID: owner, AcceptedByID: bob,
	})
	if err != nil {
		t.Fatal(err)
	}
	target := upsert(t, q, pendingParams(ws, owner, email, workspace.RoleMember))
	elsewhere := upsert(t, q, pendingParams(other, owner, email, workspace.RoleMember))
	otherEmail := upsert(t, q, pendingParams(ws, owner, randomEmail(), workspace.RoleMember))

	if err := q.RevokePendingInvite(ctx, db.RevokePendingInviteParams{WorkspaceID: ws, Email: strings.ToUpper(email)}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{
		target.ID: "revoked", history.ID: "accepted", elsewhere.ID: "pending", otherEmail.ID: "pending",
	} {
		if got := statusOf(t, tx, id); got != want {
			t.Errorf("invite %d is %q, want %q", id, got, want)
		}
	}
}

// MarkInviteAccepted accepts a pending invite once, and changes nothing that
// is not pending: so even a bug in Go cannot accept one twice.
func TestMarkInviteAcceptedWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, ana := newUser(t, q, randomEmail()), newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)
	inv := upsert(t, q, pendingParams(ws, owner, randomEmail(), workspace.RoleMember))
	revoked := upsert(t, q, pendingParams(ws, owner, randomEmail(), workspace.RoleMember))
	if _, err := tx.Exec(ctx, "UPDATE workspace_invites SET status = 'revoked' WHERE id = $1", revoked.ID); err != nil {
		t.Fatal(err)
	}

	mark := func(id int64) int64 {
		t.Helper()
		n, err := q.MarkInviteAccepted(ctx, db.MarkInviteAcceptedParams{ID: id, AcceptedByID: ana})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := mark(inv.ID); n != 1 {
		t.Fatalf("the pending invite: %d rows, want 1", n)
	}
	var acceptedBy *int64
	var acceptedAt *time.Time
	if err := tx.QueryRow(ctx, "SELECT accepted_by_id, accepted_at FROM workspace_invites WHERE id = $1", inv.ID).Scan(&acceptedBy, &acceptedAt); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, tx, inv.ID) != "accepted" || acceptedBy == nil || *acceptedBy != ana || acceptedAt == nil {
		t.Errorf("got status %q, accepted by %v at %v; want accepted by %d", statusOf(t, tx, inv.ID), acceptedBy, acceptedAt, ana)
	}
	if n := mark(inv.ID); n != 0 {
		t.Errorf("the same invite again: %d rows, want 0", n)
	}
	if n := mark(revoked.ID); n != 0 || statusOf(t, tx, revoked.ID) != "revoked" {
		t.Errorf("the revoked invite: %d rows, status %q; want 0, revoked", n, statusOf(t, tx, revoked.ID))
	}
}

// AddMemberIfAbsent adds a user who is not a member, and leaves a member's
// row, and role, as it is.
func TestAddMemberIfAbsentWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, ana := newUser(t, q, randomEmail()), newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)

	add := func(userID int64, role workspace.Role) workspace.Role {
		t.Helper()
		if err := q.AddMemberIfAbsent(ctx, db.AddMemberIfAbsentParams{WorkspaceID: ws, UserID: userID, Role: string(role)}); err != nil {
			t.Fatal(err)
		}
		got, err := q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: ws, UserID: userID})
		if err != nil {
			t.Fatal(err)
		}
		return workspace.Role(got)
	}
	if got := add(ana, workspace.RoleEditor); got != workspace.RoleEditor {
		t.Errorf("Ana: role %q, want editor", got)
	}
	if got := add(ana, workspace.RoleMember); got != workspace.RoleEditor {
		t.Errorf("Ana again: role %q, want editor, as before", got)
	}
	if got := add(owner, workspace.RoleMember); got != workspace.RoleOwner {
		t.Errorf("the owner: role %q, want owner, as before", got)
	}
}

// GetInviteByTokenHashForUpdate locks the invite's row until its transaction
// ends: meanwhile no other session can lock it. It runs on the pool, so that
// the other session is a real one.
func TestGetInviteByTokenHashForUpdateLocksTheRow(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	owner, _ := committedUser(t, pool)
	ws := newWorkspace(t, db.New(pool), owner)
	p := pendingParams(ws, owner, randomEmail(), workspace.RoleMember)
	inv := upsert(t, db.New(pool), p)

	// lockNoWait tries to lock the row in a session of its own, without waiting.
	lockNoWait := func() error {
		t.Helper()
		other, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Rollback(ctx) }()
		_, err = other.Exec(ctx, "SELECT 1 FROM workspace_invites WHERE id = $1 FOR UPDATE NOWAIT", inv.ID)
		return err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := db.New(tx).GetInviteByTokenHashForUpdate(ctx, p.TokenHash)
	if err != nil || got.ID != inv.ID {
		t.Fatalf("got %+v, %v; want invite %d", got, err, inv.ID)
	}
	var pgErr *pgconn.PgError
	if err := lockNoWait(); !errors.As(err, &pgErr) || pgErr.Code != "55P03" { // lock_not_available
		t.Errorf("another session locked the row while it was locked: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lockNoWait(); err != nil {
		t.Errorf("once the transaction ended, another session could not lock the row: %v", err)
	}

	if _, err := db.New(pool).GetInviteByTokenHashForUpdate(ctx, hashSecret("no such token")); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("an unknown token: got %v, want pgx.ErrNoRows", err)
	}
}
