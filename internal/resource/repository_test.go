package resource

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the repository on a real, migrated database. Like
// queries_test.go, they run only when TEST_DATABASE_URL is set.

// fill gives the workspace n files, put in straight with SQL.
func fill(t *testing.T, conn db.DBTX, workspaceID int64, n int) {
	t.Helper()
	_, err := conn.Exec(context.Background(), `INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes)
		SELECT $1, 'old.pdf', 'old/' || i, 'application/pdf', 1 FROM generate_series(1, $2) i`, workspaceID, n)
	if err != nil {
		t.Fatal(err)
	}
}

// params are the CreateResource parameters of an upload by userID.
func params(workspaceID, userID int64) db.CreateResourceParams {
	return db.CreateResourceParams{
		WorkspaceID: workspaceID, UploadedByID: userID, OriginalName: "new.pdf", FilePath: "new/key.pdf",
		MimeType: "application/pdf", SizeBytes: 1, ExtractionStatus: statusPending,
	}
}

// Create inserts the row for the owner and editors only (workspace.ErrNotFound
// for anyone else), and takes the 200th file but not the 201st.
func TestCreateWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	repo := NewRepository(tx)

	for label, userID := range map[string]int64{"a member": w.member, "an outsider": w.outsider} {
		if _, err := repo.Create(ctx, params(w.ws, userID)); !errors.Is(err, workspace.ErrNotFound) {
			t.Errorf("%s: got %v, want workspace.ErrNotFound", label, err)
		}
	}
	fill(t, tx, w.ws, maxResources-1)
	row, err := repo.Create(ctx, params(w.ws, w.editor))
	if err != nil || row.WorkspaceID != w.ws || row.UploadedByID == nil || *row.UploadedByID != w.editor {
		t.Fatalf("the 200th file: got %+v, %v; want it inserted, by the editor", row, err)
	}
	if _, err := repo.Create(ctx, params(w.ws, w.owner)); !errors.Is(err, ErrLimitReached) {
		t.Errorf("the 201st file: got %v, want ErrLimitReached", err)
	}
	if n := countRows(t, tx, "resources", "workspace_id", w.ws); n != maxResources {
		t.Errorf("the workspace holds %d files, want %d", n, maxResources)
	}
}

// Two uploads at the same moment cannot both take the last place. The first is
// made by hand, as Create does it: it locks the workspace, inserts the 200th
// file, and holds the lock. The second waits for the lock until the first
// commits, and only then counts: so it finds 200, and gets ErrLimitReached.
// On the pool: the two need sessions of their own.
func TestTwoUploadsAtOnceKeepTheLimitWithPostgres(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	owner := committedUser(t, pool)
	ws := newWorkspace(t, db.New(pool), owner)
	fill(t, pool, ws, maxResources-1)

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	fq := db.New(first)
	if _, err := fq.LockWorkspaceForUpload(ctx, db.LockWorkspaceForUploadParams{WorkspaceID: ws, UserID: owner}); err != nil {
		t.Fatal(err)
	}
	if _, err := fq.CreateResource(ctx, params(ws, owner)); err != nil {
		t.Fatal(err)
	}

	second := make(chan error, 1)
	go func() {
		_, err := NewRepository(pool).Create(ctx, params(ws, owner))
		second <- err
	}()
	waitForLockWait(t, pool, "LockWorkspaceForUpload")
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-second; !errors.Is(err, ErrLimitReached) {
		t.Errorf("the second upload: got %v, want ErrLimitReached", err)
	}
	if n := countRows(t, pool, "resources", "workspace_id", ws); n != maxResources {
		t.Errorf("the workspace holds %d files, want %d", n, maxResources)
	}
}

// When the repository finds nothing, it answers with a sentinel, never with
// pgx's missing row.
func TestRepositorySentinelsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	repo := NewRepository(tx)
	r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")

	for _, c := range []struct {
		label string
		call  func() error
		want  error // nil: it succeeds
	}{
		{"GetMembership of an outsider", func() error { _, err := repo.GetMembership(ctx, w.ws, w.outsider); return err }, workspace.ErrNotMember},
		{"GetForUser of an outsider", func() error { _, err := repo.GetForUser(ctx, r.ID, w.outsider); return err }, ErrNotFound},
		{"GetForUser of no resource", func() error { _, err := repo.GetForUser(ctx, r.ID+1_000_000, w.owner); return err }, ErrNotFound},
		{"Delete by a member", func() error { _, err := repo.Delete(ctx, r.ID, w.ws, w.member); return err }, ErrNotFound},
		{"Delete by the editor", func() error { _, err := repo.Delete(ctx, r.ID, w.ws, w.editor); return err }, nil},
		{"Delete by the editor again", func() error { _, err := repo.Delete(ctx, r.ID, w.ws, w.editor); return err }, ErrNotFound},
	} {
		if err := c.call(); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.label, err, c.want)
		}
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

func (tx failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, tx.marker) {
		return errRow{errDropped}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// errRow is a pgx.Row whose Scan fails with err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }
