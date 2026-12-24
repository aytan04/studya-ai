package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
		{"Delete by a member", func() error { _, err := repo.Delete(ctx, ws, member); return err }, ErrNotFound},
		{"Delete of no workspace", func() error { _, err := repo.Delete(ctx, -1, owner); return err }, ErrNotFound},
		{"Delete by the owner", func() error { _, err := repo.Delete(ctx, ws, owner); return err }, nil},
		{"Delete by the owner again", func() error { _, err := repo.Delete(ctx, ws, owner); return err }, ErrNotFound},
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

// Delete returns the storage keys of the workspace's files, in the order they
// were uploaded, with their Gemini copies, and none of another workspace's. A
// delete that is refused returns none.
func TestDeleteReturnsTheFileKeysWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	repo := NewRepository(tx)
	owner, member, other := newUser(t, q), newUser(t, q), newUser(t, q)
	ws, otherWS := newWorkspace(t, q, owner), newWorkspace(t, q, other)
	addMember(t, q, ws, member, RoleMember)
	file := func(workspaceID int64, key string) int64 {
		return insertID(t, tx, "INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes) VALUES ($1, 'a.pdf', $2, 'application/pdf', 1) RETURNING id", workspaceID, key)
	}
	file(ws, "1/first.pdf")
	file(otherWS, "2/other.pdf")
	second := file(ws, "1/second.png")
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, "UPDATE resources SET gemini_file_name = 'files/abc', gemini_expires_at = $2 WHERE id = $1", second, expires); err != nil {
		t.Fatal(err)
	}

	if files, err := repo.Delete(ctx, ws, member); !errors.Is(err, ErrNotFound) || files != nil {
		t.Errorf("Delete by a member: got %v, %v; want no files, ErrNotFound", files, err)
	}
	files, err := repo.Delete(ctx, ws, owner)
	if err != nil || len(files) != 2 {
		t.Fatalf("Delete by the owner: got %v, %v; want two files", files, err)
	}
	if f := files[0]; f.FilePath != "1/first.pdf" || f.GeminiFileName != nil || f.GeminiExpiresAt != nil {
		t.Errorf("first file: got %+v, want 1/first.pdf without a Gemini copy", f)
	}
	if f := files[1]; f.FilePath != "1/second.png" || f.GeminiFileName == nil || *f.GeminiFileName != "files/abc" ||
		f.GeminiExpiresAt == nil || !f.GeminiExpiresAt.Equal(expires) {
		t.Errorf("second file: got %+v, want 1/second.png with its Gemini copy", f)
	}
}

// An upload is inserting its row while the owner deletes the workspace. The
// upload goes first, by hand, as resource.Repository.Create does it: it locks
// the workspace, inserts its row, and holds the lock. The delete must wait for
// that lock before it reads the keys, so that its keys hold the upload's file:
// no file may stay on the disk without a row. On the pool: the two need
// sessions of their own.
func TestDeleteWaitsForAnUploadWithPostgres(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	owner := committedUser(t, pool)
	ws := newWorkspace(t, db.New(pool), owner)

	upload, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upload.Rollback(ctx) }()
	uq := db.New(upload)
	if _, err := uq.LockWorkspaceForUpload(ctx, db.LockWorkspaceForUploadParams{WorkspaceID: ws, UserID: owner}); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("%d/late.pdf", ws)
	if _, err := uq.CreateResource(ctx, db.CreateResourceParams{
		WorkspaceID: ws, UploadedByID: owner, OriginalName: "late.pdf", FilePath: key,
		MimeType: "application/pdf", SizeBytes: 1, ExtractionStatus: "pending",
	}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		files []db.ListWorkspaceFileKeysRow
		err   error
	}
	deleted := make(chan result, 1)
	go func() {
		files, err := NewRepository(pool).Delete(ctx, ws, owner)
		deleted <- result{files, err}
	}()
	waitForLockWait(t, pool, "LockWorkspaceForDelete")
	if err := upload.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	got := <-deleted
	if got.err != nil || len(got.files) != 1 || got.files[0].FilePath != key {
		t.Errorf("the delete: got %v, %v; want the upload's key %s", got.files, got.err, key)
	}
}

// waitForLockWait waits, 5 seconds at most, until another session of this
// database waits for a lock in the sqlc query called name. Its SQL starts with
// sqlc's "-- name: <name>", which pg_stat_activity shows.
func waitForLockWait(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		err := pool.QueryRow(context.Background(), `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
			  AND wait_event_type = 'Lock' AND query LIKE '%' || $1 || '%')`, "-- name: "+name+" :").Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no session ever waited for the lock in %s", name)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
