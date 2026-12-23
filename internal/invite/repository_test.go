package invite

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the repository's transactions on a real, migrated
// database. The happy paths run inside testTx. A test that a failed step
// undoes the steps before it runs on the pool and commits for real: in testTx
// a savepoint would undo even a statement that ran outside the transaction, as
// all of it runs on one connection.

// errUsed is what the check in these tests returns for an invite that is not
// pending.
var errUsed = errors.New("the invite is not pending")

// checkPending is a check for AcceptInvite that lets only a pending invite in.
func checkPending(inv db.WorkspaceInvite) error {
	if inv.Status != "pending" {
		return errUsed
	}
	return nil
}

// countMembers counts the user's member rows in the workspace: 0 or 1.
func countMembers(t *testing.T, conn db.DBTX, workspaceID, userID int64) int {
	t.Helper()
	var n int
	err := conn.QueryRow(context.Background(), "SELECT count(*) FROM workspace_members WHERE workspace_id = $1 AND user_id = $2", workspaceID, userID).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// AcceptInvite makes the user a member with the invite's role and marks the
// invite accepted. A second time, check sees the invite accepted. An unknown
// token is ErrInviteNotFound, and an error from check changes nothing.
func TestAcceptInviteWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	repo := NewRepository(tx)
	owner, ana := newUser(t, q, randomEmail()), newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)
	p := pendingParams(ws, owner, randomEmail(), workspace.RoleEditor)
	invite := upsert(t, q, p)

	refused := errors.New("refused")
	_, _, err := repo.AcceptInvite(ctx, p.TokenHash, ana, func(db.WorkspaceInvite) error { return refused })
	if !errors.Is(err, refused) || countMembers(t, tx, ws, ana) != 0 || statusOf(t, tx, invite.ID) != "pending" {
		t.Fatalf("a refusing check: got %v, and the user or the invite changed", err)
	}

	got, role, err := repo.AcceptInvite(ctx, p.TokenHash, ana, checkPending)
	if err != nil || got.ID != invite.ID || got.WorkspaceID != ws || role != workspace.RoleEditor {
		t.Fatalf("got invite %+v, role %q, %v; want invite %d, editor", got, role, err, invite.ID)
	}
	if countMembers(t, tx, ws, ana) != 1 || statusOf(t, tx, invite.ID) != "accepted" {
		t.Error("the user is not a member, or the invite is not accepted")
	}
	if _, _, err := repo.AcceptInvite(ctx, p.TokenHash, ana, checkPending); !errors.Is(err, errUsed) {
		t.Errorf("the same token again: got %v, want check to see it used", err)
	}
	// A check with a bug, which lets the used invite through: the SQL still
	// refuses to accept it twice.
	bob := newUser(t, q, randomEmail())
	if _, _, err := repo.AcceptInvite(ctx, p.TokenHash, bob, func(db.WorkspaceInvite) error { return nil }); !errors.Is(err, ErrInviteNotPending) {
		t.Errorf("a check that lets anything in: got %v, want ErrInviteNotPending", err)
	}
	if _, _, err := repo.AcceptInvite(ctx, hashSecret("no such token"), ana, checkPending); !errors.Is(err, ErrInviteNotFound) {
		t.Errorf("an unknown token: got %v, want ErrInviteNotFound", err)
	}
}

// A user who is a member already keeps their role, and the invite is used up.
func TestAcceptInviteByAMemberWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	owner, ana := newUser(t, q, randomEmail()), newUser(t, q, randomEmail())
	ws := newWorkspace(t, q, owner)
	if _, err := q.AddMember(context.Background(), db.AddMemberParams{WorkspaceID: ws, UserID: ana, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	p := pendingParams(ws, owner, randomEmail(), workspace.RoleEditor)
	invite := upsert(t, q, p)

	_, role, err := NewRepository(tx).AcceptInvite(context.Background(), p.TokenHash, ana, checkPending)
	if err != nil || role != workspace.RoleMember {
		t.Errorf("got role %q, %v; want member, as before", role, err)
	}
	if statusOf(t, tx, invite.ID) != "accepted" {
		t.Error("the invite is not accepted")
	}
}

// AddMember makes the user a member, revokes the pending invite to their
// email, and records them with an accepted invite that has no token. A second
// time it is ErrAlreadyMember.
func TestAddMemberWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	repo := NewRepository(tx)
	owner, email := newUser(t, q, randomEmail()), randomEmail()
	ws := newWorkspace(t, q, owner)
	old := upsert(t, q, pendingParams(ws, owner, email, workspace.RoleMember)) // sent before the account existed
	bob := newUser(t, q, email)

	m := NewMember{WorkspaceID: ws, UserID: bob, InvitedByID: owner, Email: email, Role: workspace.RoleEditor}
	if err := repo.AddMember(ctx, m); err != nil {
		t.Fatal(err)
	}
	if role, err := repo.GetMembership(ctx, ws, bob); err != nil || role != workspace.RoleEditor {
		t.Errorf("Bob's role: %q, %v; want editor", role, err)
	}
	if statusOf(t, tx, old.ID) != "revoked" {
		t.Error("the pending invite was not revoked")
	}
	var status string
	var invitedBy int64
	var acceptedBy *int64
	var tokenHash *string
	err := tx.QueryRow(ctx, `SELECT status, invited_by_id, accepted_by_id, token_hash FROM workspace_invites
		WHERE workspace_id = $1 AND email = $2 AND id <> $3`, ws, email, old.ID).Scan(&status, &invitedBy, &acceptedBy, &tokenHash)
	if err != nil {
		t.Fatal(err)
	}
	if status != "accepted" || invitedBy != owner || acceptedBy == nil || *acceptedBy != bob || tokenHash != nil {
		t.Errorf("got %s, invited by %d, accepted by %v, token %v; want accepted by Bob, with no token", status, invitedBy, acceptedBy, tokenHash)
	}
	if err := repo.AddMember(ctx, m); !errors.Is(err, ErrAlreadyMember) {
		t.Errorf("a second time: got %v, want ErrAlreadyMember", err)
	}
}

// failOn is a Conn whose transactions fail the sqlc query called name, as if
// the connection dropped there. Every other statement goes to the transaction
// underneath.
type failOn struct {
	database.Conn
	name string
}

func (c failOn) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := c.Conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	// sqlc starts each statement with "-- name: <name> :<kind>".
	return failingTx{tx, "-- name: " + c.name + " :"}, nil
}

var errDropped = errors.New("connection dropped")

type failingTx struct {
	pgx.Tx
	marker string
}

func (tx failingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, tx.marker) {
		return pgconn.CommandTag{}, errDropped
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, tx.marker) {
		return errRow{errDropped}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// errRow is a pgx.Row whose Scan fails with err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// When marking the invite accepted fails, AcceptInvite undoes the member row
// it had inserted: the user is not in, and the invite stays pending, so the
// link still works. On the pool; see the top of the file.
func TestAcceptInviteIsOneTransactionWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	owner, _ := committedUser(t, pool)
	ana, email := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	p := pendingParams(ws, owner, email, workspace.RoleMember)
	invite := upsert(t, q, p)

	_, _, err := NewRepository(failOn{pool, "MarkInviteAccepted"}).AcceptInvite(context.Background(), p.TokenHash, ana, checkPending)
	if !errors.Is(err, errDropped) {
		t.Fatalf("got %v, want the update's error", err)
	}
	if countMembers(t, pool, ws, ana) != 0 || statusOf(t, pool, invite.ID) != "pending" {
		t.Error("the member row was left, or the invite changed")
	}
}

// When recording the accepted invite fails, AddMember undoes the member row
// and the revoke it had made. On the pool; see the top of the file.
func TestAddMemberIsOneTransactionWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	owner, _ := committedUser(t, pool)
	bob, email := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	old := upsert(t, q, pendingParams(ws, owner, email, workspace.RoleMember))

	m := NewMember{WorkspaceID: ws, UserID: bob, InvitedByID: owner, Email: email, Role: workspace.RoleEditor}
	if err := NewRepository(failOn{pool, "CreateAcceptedInvite"}).AddMember(context.Background(), m); !errors.Is(err, errDropped) {
		t.Fatalf("got %v, want the insert's error", err)
	}
	if countMembers(t, pool, ws, bob) != 0 || statusOf(t, pool, old.ID) != "pending" {
		t.Error("the member row was left, or the pending invite stayed revoked")
	}
}

// Two requests with the same link at the same moment: the second one waits
// for the row lock until the first one is done, and then sees the invite
// accepted. Only the first one gets in, and the member row is made once. On
// the pool: the two requests need sessions of their own.
func TestTwoAcceptsAtOnceWithPostgres(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	q := db.New(pool)
	owner, _ := committedUser(t, pool)
	ana, email := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	p := pendingParams(ws, owner, email, workspace.RoleMember)
	upsert(t, q, p)
	repo := NewRepository(pool)

	// The first request stops inside its transaction, holding the lock, until
	// release. t.Cleanup releases it even when the test fails.
	locked, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		_, _, err := repo.AcceptInvite(ctx, p.TokenHash, ana, func(inv db.WorkspaceInvite) error {
			close(locked)
			<-release
			return checkPending(inv)
		})
		first <- err
	}()
	select {
	case <-locked:
	case err := <-first:
		t.Fatalf("the first request ended before it locked the invite: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the first request never locked the invite")
	}

	go func() {
		_, _, err := repo.AcceptInvite(ctx, p.TokenHash, ana, checkPending)
		second <- err
	}()
	waitForLockWait(t, pool)
	releaseOnce()

	if err := <-first; err != nil {
		t.Errorf("the first request: %v", err)
	}
	if err := <-second; !errors.Is(err, errUsed) {
		t.Errorf("the second request: got %v, want it to see the invite used", err)
	}
	if n := countMembers(t, pool, ws, ana); n != 1 {
		t.Errorf("%d member rows, want 1", n)
	}
}

// waitForLockWait waits, 5 seconds at most, until another session of this
// database waits for a lock in GetInviteByTokenHashForUpdate. Its SQL starts
// with sqlc's "-- name: GetInviteByTokenHashForUpdate", which pg_stat_activity
// shows.
func waitForLockWait(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		err := pool.QueryRow(context.Background(), `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
			  AND wait_event_type = 'Lock' AND query LIKE '%GetInviteByTokenHashForUpdate%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the second request never waited for the lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
