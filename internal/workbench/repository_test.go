package workbench

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
)

// These tests check the repository on a real, migrated database. Like
// queries_test.go, they run only when TEST_DATABASE_URL is set.
//
// The tests of what a failure undoes, and of two changes at the same moment,
// run on the pool and commit for real. In testutil.Tx a savepoint would undo
// even a statement that wrongly ran outside SetResources' transaction, as all
// of it runs on one connection. When they end, testutil deletes the users
// they made, and with them the rest.

// SetResources replaces the whole list, and answers with the new one, by
// name: after a and b, a change to c and b leaves exactly b and c. Its own SQL
// refuses who may not change the workbench (ErrNotFound), and an id of
// another workspace (ErrInvalidResources), and then the old list stays.
func TestSetResourcesWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)
	a, b, c := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf"), newResource(t, tx, w.ws, "c.pdf")
	foreign := newResource(t, tx, w.otherWS, "foreign.pdf")
	repo := NewRepository(tx)

	set := func(userID int64, ids []int64) ([]db.ListWorkbenchResourcesRow, error) {
		t.Helper()
		return repo.SetResources(ctx, w.workbench, w.ws, userID, ids)
	}
	list, err := set(w.editor, []int64{b, a})
	if err != nil || len(list) != 2 || list[0].ID != a || list[1].ID != b {
		t.Fatalf("b and a: got %+v, %v; want a, then b", list, err)
	}
	list, err = set(w.owner, []int64{c, b})
	if err != nil || len(list) != 2 || list[0].ID != b || list[1].ID != c || !slices.Equal(linked(t, tx, w.workbench), sorted(b, c)) {
		t.Errorf("c and b: got %+v, %v; want exactly b and c: a is gone", list, err)
	}
	for label, userID := range map[string]int64{"a member": w.member, "an outsider": w.outsider} {
		if _, err := set(userID, []int64{a}); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v, want ErrNotFound", label, err)
		}
	}
	if _, err := set(w.owner, []int64{a, foreign}); !errors.Is(err, ErrInvalidResources) {
		t.Errorf("another workspace's: got %v, want ErrInvalidResources", err)
	}
	if got := linked(t, tx, w.workbench); !slices.Equal(got, sorted(b, c)) {
		t.Errorf("after the refused changes: linked %v, want b and c", got)
	}
	if list, err = set(w.owner, []int64{}); err != nil || len(list) != 0 || len(linked(t, tx, w.workbench)) != 0 {
		t.Errorf("none: got %+v, %v; want no resources", list, err)
	}
}

// committedWorkbench is a workbench, made for real on the pool, with three
// resources of its workspace and one of another.
type committedWorkbench struct {
	ws, owner, workbench int64
	a, b, c, foreign     int64
}

func newCommittedWorkbench(t *testing.T, pool *pgxpool.Pool) committedWorkbench {
	t.Helper()
	w := committedWorkbench{owner: testutil.NewUser(t, pool).ID}
	w.ws = testutil.NewWorkspace(t, pool, w.owner).ID
	w.workbench = newWorkbench(t, pool, w.ws, w.owner, "Cells")
	w.a, w.b, w.c = newResource(t, pool, w.ws, "a.pdf"), newResource(t, pool, w.ws, "b.pdf"), newResource(t, pool, w.ws, "c.pdf")
	other := testutil.NewWorkspace(t, pool, testutil.NewUser(t, pool).ID)
	w.foreign = newResource(t, pool, other.ID, "foreign.pdf")
	return w
}

// updatedAt reads the workbench's updated_at straight from the table.
func updatedAt(t *testing.T, conn db.DBTX, workbenchID int64) time.Time {
	t.Helper()
	var at time.Time
	if err := conn.QueryRow(context.Background(), "SELECT updated_at FROM workbenches WHERE id = $1", workbenchID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// All or nothing. When an id is wrong, or the last step fails, the old links
// stay as they were and so does updated_at: the old ones were unlinked, and
// the good ids linked, inside the transaction that was undone. A change that
// works moves updated_at. On the pool; see the top of the file.
func TestSetResourcesIsAllOrNothingWithPostgres(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	w := newCommittedWorkbench(t, pool)
	repo := NewRepository(pool)
	if _, err := repo.SetResources(ctx, w.workbench, w.ws, w.owner, []int64{w.a, w.b}); err != nil {
		t.Fatal(err)
	}
	before := updatedAt(t, pool, w.workbench)

	for _, tt := range []struct {
		label string
		repo  Repository
		ids   []int64
		want  error
	}{
		{"an id of another workspace", repo, []int64{w.c, w.foreign}, ErrInvalidResources},
		{"an id of no resource", repo, []int64{w.c, w.foreign + 1_000_000}, ErrInvalidResources},
		{"the last step fails", NewRepository(failOn{pool, "TouchWorkbench"}), []int64{w.c}, errDropped},
	} {
		if _, err := tt.repo.SetResources(ctx, w.workbench, w.ws, w.owner, tt.ids); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.label, err, tt.want)
		}
		if got := linked(t, pool, w.workbench); !slices.Equal(got, sorted(w.a, w.b)) {
			t.Errorf("%s: linked %v, want the old list %v", tt.label, got, sorted(w.a, w.b))
		}
		if at := updatedAt(t, pool, w.workbench); !at.Equal(before) {
			t.Errorf("%s: updated_at moved from %v to %v", tt.label, before, at)
		}
	}

	if _, err := repo.SetResources(ctx, w.workbench, w.ws, w.owner, []int64{w.c}); err != nil {
		t.Fatal(err)
	}
	if at := updatedAt(t, pool, w.workbench); !at.After(before) {
		t.Errorf("a change that works: updated_at %v, want it after %v", at, before)
	}
}

// Two changes at the same moment run one after the other, never mixed. The
// first is made by hand: it locks the workbench, and holds the lock. The
// second waits for the lock until the first commits, and only then removes
// the old links: the first one's. So c alone is left, not a, b and c. On the
// pool: the two changes need sessions of their own.
func TestTwoSetResourcesAtOnceWithPostgres(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	w := newCommittedWorkbench(t, pool)

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	fq := db.New(first)
	if _, err := fq.LockWorkbench(ctx, db.LockWorkbenchParams{ID: w.workbench, WorkspaceID: w.ws, UserID: w.owner}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		list []db.ListWorkbenchResourcesRow
		err  error
	}
	second := make(chan result, 1)
	go func() {
		list, err := NewRepository(pool).SetResources(ctx, w.workbench, w.ws, w.owner, []int64{w.c})
		second <- result{list, err}
	}()
	waitForLockWait(t, pool, "LockWorkbench")

	if err := fq.ClearWorkbenchResources(ctx, w.workbench); err != nil {
		t.Fatal(err)
	}
	if _, err := fq.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.workbench, ResourceIds: []int64{w.a, w.b}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	got := <-second
	if got.err != nil || len(got.list) != 1 || got.list[0].ID != w.c {
		t.Errorf("the second change: got %+v, %v; want c alone", got.list, got.err)
	}
	if ids := linked(t, pool, w.workbench); !slices.Equal(ids, []int64{w.c}) {
		t.Errorf("linked %v, want c (%d) alone: the two changes mixed", ids, w.c)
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
