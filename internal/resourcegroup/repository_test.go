package resourcegroup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the repository on a real, migrated database. Like
// queries_test.go, they run only when TEST_DATABASE_URL is set.

// AddResource puts a resource of the group's workspace in once, and marks the
// group changed only when it added a row. A resource of another workspace,
// and one that does not exist, are ErrResourceNotFound, and change nothing.
// RemoveResource takes one out, and one that is not in the group is fine.
func TestAddAndRemoveResourceWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	repo := NewRepository(tx)
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	foreign := newResource(t, tx, w.otherWS, "f.pdf")

	// A group with an old updated_at, which only a change moves on. The
	// trigger sets updated_at on every UPDATE, so the old time goes in with
	// the INSERT, and so does a, which is in the group already.
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	var group int64
	if err := tx.QueryRow(ctx, "INSERT INTO resource_groups (workspace_id, name, created_at, updated_at) VALUES ($1, 'Old', $2, $2) RETURNING id", w.ws, old).Scan(&group); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO resource_group_items (group_id, resource_id) VALUES ($1, $2)", group, a); err != nil {
		t.Fatal(err)
	}

	got, err := repo.AddResource(ctx, group, w.ws, w.editor, a)
	if err != nil || !slices.Equal(got.ResourceIds, []int64{a}) || !got.UpdatedAt.Equal(old) {
		t.Errorf("adding a, which is in it already: got %v, %v, updated %v; want [a] and no change", got.ResourceIds, err, got.UpdatedAt)
	}
	got, err = repo.AddResource(ctx, group, w.ws, w.editor, b)
	if err != nil || !slices.Equal(got.ResourceIds, []int64{a, b}) || !got.UpdatedAt.After(old) {
		t.Errorf("adding b: got %v, %v, updated %v; want [a b], marked changed", got.ResourceIds, err, got.UpdatedAt)
	}
	for label, resource := range map[string]int64{"another workspace's": foreign, "no such resource": foreign + 1_000_000} {
		if _, err := repo.AddResource(ctx, group, w.ws, w.editor, resource); !errors.Is(err, ErrResourceNotFound) {
			t.Errorf("adding %s: got %v, want ErrResourceNotFound", label, err)
		}
	}
	if items := itemsOf(t, tx, group); !slices.Equal(items, []int64{a, b}) {
		t.Errorf("the group holds %v, want [a b]", items)
	}

	for i := 1; i <= 2; i++ {
		got, err = repo.RemoveResource(ctx, group, w.ws, w.editor, b)
		if err != nil || !slices.Equal(got.ResourceIds, []int64{a}) {
			t.Errorf("removing b, number %d: got %v, %v; want [a]", i, got.ResourceIds, err)
		}
	}
}

// When the repository finds nothing, it answers with a sentinel, never with
// pgx's missing row. Every write is refused to a member.
func TestRepositorySentinelsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	repo := NewRepository(tx)
	a := newResource(t, tx, w.ws, "a.pdf")

	for _, c := range []struct {
		label string
		call  func() error
		want  error // nil: it succeeds
	}{
		{"GetMembership of an outsider", func() error { _, err := repo.GetMembership(ctx, w.ws, w.outsider); return err }, workspace.ErrNotMember},
		{"GetForUser of an outsider", func() error { _, err := repo.GetForUser(ctx, w.group, w.outsider); return err }, ErrNotFound},
		{"GetForUser of no group", func() error { _, err := repo.GetForUser(ctx, w.group+1_000_000, w.owner); return err }, ErrNotFound},
		{"Get of no group", func() error { _, err := repo.Get(ctx, w.group+1_000_000); return err }, ErrNotFound},
		{"Rename by a member", func() error { return repo.Rename(ctx, w.group, w.ws, w.member, "Mine") }, ErrNotFound},
		{"Delete by a member", func() error { return repo.Delete(ctx, w.group, w.ws, w.member) }, ErrNotFound},
		{"AddResource by a member", func() error { _, err := repo.AddResource(ctx, w.group, w.ws, w.member, a); return err }, ErrNotFound},
		{"RemoveResource by a member", func() error { _, err := repo.RemoveResource(ctx, w.group, w.ws, w.member, a); return err }, ErrNotFound},
		{"AddResource by the editor", func() error { _, err := repo.AddResource(ctx, w.group, w.ws, w.editor, a); return err }, nil},
		{"Delete by the editor", func() error { return repo.Delete(ctx, w.group, w.ws, w.editor) }, nil},
		{"Delete by the editor again", func() error { return repo.Delete(ctx, w.group, w.ws, w.editor) }, ErrNotFound},
	} {
		if err := c.call(); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.label, err, c.want)
		}
	}
	if countRows(t, tx, "resources", "id", a) != 1 {
		t.Error("deleting the group deleted its resource")
	}
}
