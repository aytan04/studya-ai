package workspace

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// These tests check the repository, Access and the service on a real, migrated
// database. All but one run inside the transaction testTx rolls back, where
// CreateWithOwner's transaction is a savepoint. Like queries_test.go, they run
// only when TEST_DATABASE_URL is set.

// CreateWithOwner inserts the workspace and makes the owner a member.
func TestCreateWithOwnerWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	owner := newUser(t, db.New(tx))
	repo := NewRepository(tx)

	ws, err := repo.CreateWithOwner(ctx, "Biology", owner)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Name != "Biology" || ws.OwnerID != owner {
		t.Errorf("got %+v, want Biology owned by user %d", ws, owner)
	}
	if role, err := repo.GetMembership(ctx, ws.ID, owner); err != nil || role != RoleOwner {
		t.Errorf("the owner's role: got %q, %v; want owner", role, err)
	}
}

// failMemberInsert is a Conn whose transactions fail the INSERT INTO
// workspace_members, as if the connection dropped between the two inserts of
// CreateWithOwner. Every other query goes to the transaction underneath.
type failMemberInsert struct{ database.Conn }

func (c failMemberInsert) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := c.Conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return failingTx{tx}, nil
}

var errDropped = errors.New("connection dropped")

type failingTx struct{ pgx.Tx }

func (tx failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "INSERT INTO workspace_members") {
		return errRow{errDropped}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// errRow is a pgx.Row whose Scan fails with err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// When the owner's member row cannot be inserted, CreateWithOwner fails, and
// the workspace it had inserted is gone too: no workspace is left without an
// owner who can get into it.
//
// This test runs on the pool, not in testTx, and commits for real. In testTx a
// savepoint would undo even an insert made outside WithTx's transaction, as
// all of it runs on one connection. On the pool such an insert is committed at
// once, and a rollback cannot undo it, as in the app. Deleting the user it
// made, when it ends, deletes their workspaces with them.
func TestCreateWithOwnerUndoesTheWorkspaceWhenTheMemberRowFails(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	owner := committedUser(t, pool)

	_, err := NewRepository(failMemberInsert{pool}).CreateWithOwner(ctx, "Biology", owner)
	if !errors.Is(err, errDropped) {
		t.Fatalf("got %v, want the member insert's error", err)
	}
	var left int64
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM workspaces WHERE owner_id = $1", owner).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d workspaces of the owner are left, want 0", left)
	}
}

// When the repository finds nothing it answers with a sentinel error, never
// with pgx's missing row: ErrNotMember for a user not in the workspace,
// ErrNotFound for a write that may not change it.
func TestRepositorySentinelsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	repo := NewRepository(tx)
	owner, member, outsider := newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, member, RoleMember)

	for _, c := range []struct {
		label string
		call  func() error
		want  error // nil: it succeeds
	}{
		{"GetMembership of an outsider", func() error { _, err := repo.GetMembership(ctx, ws, outsider); return err }, ErrNotMember},
		{"GetMembership in no workspace", func() error { _, err := repo.GetMembership(ctx, -1, owner); return err }, ErrNotMember},
		{"GetForUser of an outsider", func() error { _, err := repo.GetForUser(ctx, ws, outsider); return err }, ErrNotMember},
		{"UpdateName by a member", func() error { _, err := repo.UpdateName(ctx, ws, member, "Mine"); return err }, ErrNotFound},
		{"Delete by a member", func() error { return repo.Delete(ctx, ws, member) }, ErrNotFound},
		{"Delete of no workspace", func() error { return repo.Delete(ctx, -1, owner) }, ErrNotFound},
		{"Delete by the owner", func() error { return repo.Delete(ctx, ws, owner) }, nil},
		{"Delete by the owner again", func() error { return repo.Delete(ctx, ws, owner) }, ErrNotFound},
	} {
		if err := c.call(); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.label, err, c.want)
		}
	}
}

// Require on the real repository: not a member comes out as 404, a role that
// may not do the thing as 403.
func TestRequireWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, editor, outsider := newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, editor, RoleEditor)
	newWorkspace(t, q, outsider)
	access := NewAccess(NewRepository(tx))

	if role, err := access.Require(ctx, owner, ws, PermManage); err != nil || role != RoleOwner {
		t.Errorf("owner: got %q, %v; want owner", role, err)
	}
	if role, err := access.Require(ctx, editor, ws, PermEdit); err != nil || role != RoleEditor {
		t.Errorf("editor: got %q, %v; want editor", role, err)
	}
	for _, c := range []struct {
		name        string
		userID      int64
		workspaceID int64
		perm        Permission
		want        int
	}{
		{"editor managing", editor, ws, PermManage, http.StatusForbidden},
		{"outsider", outsider, ws, PermView, http.StatusNotFound},
		{"no such workspace", owner, -1, PermView, http.StatusNotFound},
	} {
		_, err := access.Require(ctx, c.userID, c.workspaceID, c.perm)
		if err == nil {
			t.Errorf("%s: got no error, want %d", c.name, c.want)
		} else if got := response.FromError(err).Status; got != c.want {
			t.Errorf("%s: got %d (%v), want %d", c.name, got, err, c.want)
		}
	}
}
