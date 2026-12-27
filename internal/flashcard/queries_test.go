package flashcard

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/flashcards.sql through the
// repository, on a real, migrated database. They run only when
// TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).

// dbWorld is a workspace with its owner, an editor and a member, and an
// outsider, in conn.
type dbWorld struct {
	conn                            db.DBTX
	repo                            Repository
	ws                              int64
	owner, editor, member, outsider int64
}

func newDBWorld(t *testing.T, conn database.Conn) dbWorld {
	t.Helper()
	w := dbWorld{conn: conn, repo: NewRepository(conn)}
	w.owner = testutil.NewUser(t, conn).ID
	w.ws = testutil.NewWorkspace(t, conn, w.owner).ID
	w.editor, w.member, w.outsider = testutil.NewUser(t, conn).ID, testutil.NewUser(t, conn).ID, testutil.NewUser(t, conn).ID
	testutil.AddMember(t, conn, w.ws, w.editor, "editor")
	testutil.AddMember(t, conn, w.ws, w.member, "member")
	return w
}

// set makes a set of the workspace with n cards, at the positions 0 to n-1,
// and returns its id and the cards' ids, in order.
func (w dbWorld) set(t *testing.T, n int, change ...func(*db.FlashcardSet)) (int64, []int64) {
	t.Helper()
	set := testutil.NewFlashcardSet(t, w.conn, w.ws, change...).ID
	ids := make([]int64, 0, n)
	for range n {
		ids = append(ids, testutil.NewFlashcard(t, w.conn, set).ID)
	}
	return set, ids
}

// order is the ids of the set's cards in their order, and their positions.
func (w dbWorld) order(t *testing.T, setID int64) ([]int64, []int32) {
	t.Helper()
	cards, err := db.New(w.conn).ListFlashcards(context.Background(), setID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	var positions []int32
	for _, c := range cards {
		ids, positions = append(ids, c.ID), append(positions, c.Position)
	}
	return ids, positions
}

// updatedAt is the set's updated_at.
func (w dbWorld) updatedAt(t *testing.T, setID int64) time.Time {
	t.Helper()
	var at time.Time
	if err := w.conn.QueryRow(context.Background(), "SELECT updated_at FROM flashcard_sets WHERE id = $1", setID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// pick returns the ids at these indexes.
func pick(ids []int64, indexes ...int) []int64 {
	out := make([]int64, 0, len(indexes))
	for _, i := range indexes {
		out = append(out, ids[i])
	}
	return out
}

// A set and its cards in one transaction, the cards at the positions 0, 1,
// 2, … in the AI's order; only for a user who may edit the workspace.
func TestCreateSetWithCards(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set, cards, err := w.repo.CreateSet(ctx, w.ws, w.editor, "Hüceyrə", "Hüceyrənin hissələri.", goodCards(1, 3))
	if err != nil {
		t.Fatal(err)
	}
	if set.WorkspaceID != w.ws || set.Title != "Hüceyrə" || set.Description != "Hüceyrənin hissələri." || set.CreatedByID == nil || *set.CreatedByID != w.editor {
		t.Errorf("the set: %+v", set)
	}
	for i, c := range cards {
		if c.SetID != set.ID || c.Position != int32(i) || c.Front != goodCards(1, 3)[i].Front || (i > 0 && c.ID <= cards[i-1].ID) { //nolint:gosec // G115: 3 cards
			t.Errorf("card %d: %+v", i, c)
		}
	}
	row, err := w.repo.GetSetForUser(ctx, set.ID, w.member)
	if err != nil || row.CardCount != 3 || row.Role != "member" {
		t.Errorf("GetSetForUser as the member = %+v, %v; want 3 cards and the role", row, err)
	}
	for _, userID := range []int64{w.member, w.outsider} {
		if _, _, err := w.repo.CreateSet(ctx, w.ws, userID, "Mine", "", goodCards(1, 1)); !errors.Is(err, workspace.ErrNotFound) {
			t.Errorf("CreateSet as %d = %v, want workspace.ErrNotFound", userID, err)
		}
	}
	if list, _ := w.repo.ListSets(ctx, w.ws); len(list) != 1 {
		t.Errorf("%d sets in the workspace, want only the editor's", len(list))
	}
}

// When a card cannot be saved, the set is not saved either. On the pool: in
// a test's transaction, a savepoint would hide a stray insert.
func TestCreateSetIsAllOrNothing(t *testing.T) {
	w := newDBWorld(t, testutil.DB(t))
	cards := []Card{{Front: "Mitosis", Back: "Division into two."}, {Front: "Bad\x00front", Back: "Postgres refuses a NUL in a text."}}
	if _, _, err := w.repo.CreateSet(context.Background(), w.ws, w.owner, "Broken", "", cards); err == nil {
		t.Fatal("CreateSet saved a card with a NUL byte")
	}
	var sets, saved int
	if err := w.conn.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM flashcard_sets WHERE workspace_id = $1),
		(SELECT count(*) FROM flashcards f JOIN flashcard_sets s ON s.id = f.set_id WHERE s.workspace_id = $1)`, w.ws).Scan(&sets, &saved); err != nil {
		t.Fatal(err)
	}
	if sets != 0 || saved != 0 {
		t.Errorf("%d sets and %d cards left, want none", sets, saved)
	}
}

// The list: the most recently changed set first, each with its count; a
// change of a card changes its set.
func TestListSetsNewestChangedFirst(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	hours := func(n int) func(*db.FlashcardSet) {
		return func(s *db.FlashcardSet) { s.UpdatedAt = time.Now().Add(-time.Duration(n) * time.Hour) }
	}
	older, _ := w.set(t, 2, hours(2))
	newer, _ := w.set(t, 0, hours(1))
	other := testutil.NewWorkspace(t, w.conn, w.owner).ID
	testutil.NewFlashcardSet(t, w.conn, other)

	counts := map[int64]int64{older: 2, newer: 0}
	ids := func() []int64 {
		t.Helper()
		list, err := w.repo.ListSets(ctx, w.ws)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, s := range list {
			out = append(out, s.ID)
			if s.CardCount != counts[s.ID] {
				t.Errorf("set %d has %d cards, want %d", s.ID, s.CardCount, counts[s.ID])
			}
		}
		return out
	}
	if got := ids(); !slices.Equal(got, []int64{newer, older}) {
		t.Errorf("ListSets = %v, want %v", got, []int64{newer, older})
	}
	if _, err := w.repo.AddCard(ctx, older, w.editor, Card{Front: "Mitosis", Back: "Division."}); err != nil {
		t.Fatal(err)
	}
	counts[older] = 3
	if got := ids(); !slices.Equal(got, []int64{older, newer}) {
		t.Errorf("after a card was added: %v, want %v", got, []int64{older, newer})
	}
}

// A move puts the card at its place, keeps the others in their order, and
// numbers the cards 0, 1, 2, … again, gaps too.
func TestMoveCard(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set, ids := w.set(t, 7)
	front := func(id int64) Card {
		t.Helper()
		c, err := db.New(w.conn).GetFlashcard(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return Card{Front: c.Front, Back: c.Back}
	}
	move := func(id int64, to int) db.Flashcard {
		t.Helper()
		c, err := w.repo.UpdateCard(ctx, set, id, w.editor, front(id), &to)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := move(ids[5], 0); c.Position != 0 {
		t.Errorf("the moved card is at %d, want 0", c.Position)
	}
	got, positions := w.order(t, set)
	if want := pick(ids, 5, 0, 1, 2, 3, 4, 6); !slices.Equal(got, want) || !slices.Equal(positions, []int32{0, 1, 2, 3, 4, 5, 6}) {
		t.Errorf("after moving card 5 to 0: %v at %v, want %v at 0 to 6", got, positions, want)
	}
	if c := move(ids[1], 999); c.Position != 6 {
		t.Errorf("a card moved to 999 is at %d, want 6, the end", c.Position)
	}
	got, _ = w.order(t, set)
	if want := pick(ids, 5, 0, 2, 3, 4, 6, 1); !slices.Equal(got, want) {
		t.Errorf("after moving card 1 to 999: %v, want %v", got, want)
	}

	// With a gap: card 3 is deleted, then card 6 moves to the third place.
	if err := w.repo.DeleteCard(ctx, set, ids[3], w.editor); err != nil {
		t.Fatal(err)
	}
	move(ids[6], 2)
	got, positions = w.order(t, set)
	if want := pick(ids, 5, 0, 6, 2, 4, 1); !slices.Equal(got, want) || !slices.Equal(positions, []int32{0, 1, 2, 3, 4, 5}) {
		t.Errorf("after the gap and the move: %v at %v, want %v at 0 to 5", got, positions, want)
	}
}

// A move writes only the cards whose place changes: the others keep their
// updated_at.
func TestMoveCardWritesOnlyTheCardsThatMove(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set := testutil.NewFlashcardSet(t, w.conn, w.ws).ID
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	var ids []int64
	for range 4 {
		ids = append(ids, testutil.NewFlashcard(t, w.conn, set, func(c *db.Flashcard) { c.UpdatedAt = hourAgo }).ID)
	}
	to := 1
	if _, err := w.repo.UpdateCard(ctx, set, ids[2], w.editor, Card{Front: textOf(t, w, ids[2]), Back: "Moved."}, &to); err != nil {
		t.Fatal(err)
	}
	cards, err := db.New(w.conn).ListFlashcards(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		kept := c.UpdatedAt.Equal(hourAgo)
		if moved := c.ID == ids[1] || c.ID == ids[2]; moved == kept {
			t.Errorf("card %d at %d: updated_at %v; want it changed only for the cards that moved (%d, %d)", c.ID, c.Position, c.UpdatedAt, ids[2], ids[1])
		}
	}
}

// A delete leaves the others where they were: a gap is fine.
func TestDeleteCardKeepsTheOrder(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	set, ids := w.set(t, 5)
	if err := w.repo.DeleteCard(context.Background(), set, ids[2], w.editor); err != nil {
		t.Fatal(err)
	}
	got, positions := w.order(t, set)
	if want := pick(ids, 0, 1, 3, 4); !slices.Equal(got, want) || !slices.Equal(positions, []int32{0, 1, 3, 4}) {
		t.Errorf("after a delete: %v at %v, want %v at 0, 1, 3, 4", got, positions, want)
	}
	if err := w.repo.DeleteCard(context.Background(), set, ids[2], w.editor); !errors.Is(err, ErrCardNotFound) {
		t.Errorf("a second delete = %v, want ErrCardNotFound", err)
	}
}

// A new card goes after the highest position; a front of another card,
// typed another way, is refused; a set holds at most 200 cards.
func TestAddCardOnTheDatabase(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set := testutil.NewFlashcardSet(t, w.conn, w.ws).ID
	for _, p := range []int32{0, 1, 5} {
		testutil.NewFlashcard(t, w.conn, set, func(c *db.Flashcard) { c.Position = p })
	}
	c, err := w.repo.AddCard(ctx, set, w.editor, Card{Front: "Əlaqə", Back: "A link."})
	if err != nil || c.Position != 6 || c.SetID != set {
		t.Errorf("AddCard = %+v, %v; want it at 6", c, err)
	}
	if _, err := w.repo.AddCard(ctx, set, w.editor, Card{Front: "əlaqə.", Back: "Again."}); !errors.Is(err, ErrDuplicateFront) {
		t.Errorf("the same front again = %v, want ErrDuplicateFront", err)
	}

	empty := testutil.NewFlashcardSet(t, w.conn, w.ws).ID
	if c, err := w.repo.AddCard(ctx, empty, w.editor, Card{Front: "Mitosis", Back: "Division."}); err != nil || c.Position != 0 {
		t.Errorf("the first card of an empty set = %+v, %v; want it at 0", c, err)
	}

	full := testutil.NewFlashcardSet(t, w.conn, w.ws).ID
	if _, err := w.conn.Exec(ctx, `INSERT INTO flashcards (set_id, front, back, position)
		SELECT $1, 'Card ' || g, 'Back ' || g, g FROM generate_series(0, 199) g`, full); err != nil {
		t.Fatal(err)
	}
	if _, err := w.repo.AddCard(ctx, full, w.editor, Card{Front: "Card 200", Back: "One too many."}); !errors.Is(err, ErrSetFull) {
		t.Errorf("the 201st card = %v, want ErrSetFull", err)
	}
}

// Every change of a card marks its set as changed; a change that fails
// leaves it as it was.
func TestCardChangesTouchTheSet(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	hourAgo := func(s *db.FlashcardSet) { s.UpdatedAt = time.Now().Add(-time.Hour) }

	set, ids := w.set(t, 1, hourAgo)
	before := w.updatedAt(t, set)
	if _, err := w.repo.AddCard(ctx, set, w.editor, Card{Front: textOf(t, w, ids[0]), Back: "Again."}); !errors.Is(err, ErrDuplicateFront) {
		t.Fatalf("AddCard = %v, want ErrDuplicateFront", err)
	}
	if at := w.updatedAt(t, set); !at.Equal(before) {
		t.Errorf("a refused card changed the set's updated_at: %v, want %v", at, before)
	}

	for _, tt := range []struct {
		name   string
		change func(setID, cardID int64) error
	}{
		{"an added card", func(setID, _ int64) error {
			_, err := w.repo.AddCard(ctx, setID, w.editor, Card{Front: "Mitosis", Back: "Division."})
			return err
		}},
		{"an edited card", func(setID, cardID int64) error {
			_, err := w.repo.UpdateCard(ctx, setID, cardID, w.editor, Card{Front: "Meiosis", Back: "Four cells."}, nil)
			return err
		}},
		{"a deleted card", func(setID, cardID int64) error { return w.repo.DeleteCard(ctx, setID, cardID, w.editor) }},
	} {
		set, ids := w.set(t, 1, hourAgo)
		before := w.updatedAt(t, set)
		if err := tt.change(set, ids[0]); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if at := w.updatedAt(t, set); !at.After(before) {
			t.Errorf("%s: the set's updated_at is %v, want later than %v", tt.name, at, before)
		}
	}
}

// textOf is the front of the card.
func textOf(t *testing.T, w dbWorld, id int64) string {
	t.Helper()
	c, err := db.New(w.conn).GetFlashcard(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c.Front
}

// The queries that change a set or its cards check the role again, in SQL:
// a member's write changes nothing, even when Go does not stop it.
func TestRoleChecksInSQL(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set, ids := w.set(t, 2)
	for _, userID := range []int64{w.member, w.outsider} {
		if _, err := w.repo.UpdateSet(ctx, set, userID, "Mine", ""); !errors.Is(err, ErrSetNotFound) {
			t.Errorf("UpdateSet as %d = %v", userID, err)
		}
		if err := w.repo.DeleteSet(ctx, set, userID); !errors.Is(err, ErrSetNotFound) {
			t.Errorf("DeleteSet as %d = %v", userID, err)
		}
		if _, err := w.repo.AddCard(ctx, set, userID, Card{Front: "Mitosis", Back: "Division."}); !errors.Is(err, ErrSetNotFound) {
			t.Errorf("AddCard as %d = %v", userID, err)
		}
		if _, err := w.repo.UpdateCard(ctx, set, ids[0], userID, Card{Front: "Mitosis", Back: "Division."}, nil); !errors.Is(err, ErrSetNotFound) {
			t.Errorf("UpdateCard as %d = %v", userID, err)
		}
		if err := w.repo.DeleteCard(ctx, set, ids[0], userID); !errors.Is(err, ErrSetNotFound) {
			t.Errorf("DeleteCard as %d = %v", userID, err)
		}
	}
	if _, err := w.repo.GetSetForUser(ctx, set, w.outsider); !errors.Is(err, ErrSetNotFound) {
		t.Errorf("GetSetForUser as the outsider = %v", err)
	}
	if _, err := w.repo.GetCardForUser(ctx, ids[0], w.outsider); !errors.Is(err, ErrCardNotFound) {
		t.Errorf("GetCardForUser as the outsider = %v", err)
	}
	row, err := w.repo.GetCardForUser(ctx, ids[0], w.member)
	if err != nil || row.Role != "member" || row.SetID != set || row.WorkspaceID != w.ws {
		t.Errorf("GetCardForUser as the member = %+v, %v", row, err)
	}
	got, _ := w.order(t, set)
	if !slices.Equal(got, ids) {
		t.Errorf("the cards after the refused writes: %v, want %v", got, ids)
	}
}

// UpdateCard checks the card against the set it names, and the front
// against the set's other cards: its own front is no repeat.
func TestUpdateCardChecks(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	set, ids := w.set(t, 2)
	otherSet, otherIDs := w.set(t, 1)
	if _, err := w.repo.UpdateCard(ctx, set, otherIDs[0], w.editor, Card{Front: "Mitosis", Back: "Division."}, nil); !errors.Is(err, ErrCardNotFound) {
		t.Errorf("a card of another set = %v, want ErrCardNotFound", err)
	}
	if _, err := w.repo.UpdateCard(ctx, set, ids[0], w.editor, Card{Front: textOf(t, w, ids[1]), Back: "x"}, nil); !errors.Is(err, ErrDuplicateFront) {
		t.Errorf("the other card's front = %v, want ErrDuplicateFront", err)
	}
	own := textOf(t, w, ids[0])
	c, err := w.repo.UpdateCard(ctx, set, ids[0], w.editor, Card{Front: own, Back: "A new back."}, nil)
	if err != nil || c.Back != "A new back." || c.Front != own || c.Position != 0 {
		t.Errorf("a new back = %+v, %v", c, err)
	}
	if err := w.repo.DeleteCard(ctx, set, otherIDs[0], w.editor); !errors.Is(err, ErrCardNotFound) {
		t.Errorf("a delete of another set's card = %v, want ErrCardNotFound", err)
	}
	if got, _ := w.order(t, otherSet); !slices.Equal(got, otherIDs) {
		t.Errorf("the other set: %v, want its card kept", got)
	}
}

// UpdateFlashcard changes a card only through its own set: the set id in
// its SQL is a second guard, behind the check that UpdateCard makes in Go.
func TestUpdateFlashcardNeedsItsOwnSet(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	set, _ := w.set(t, 1)
	_, other := w.set(t, 1)
	before := textOf(t, w, other[0])
	_, err := db.New(w.conn).UpdateFlashcard(context.Background(), db.UpdateFlashcardParams{ID: other[0], SetID: set, Front: "Mitosis", Back: "Division."})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("UpdateFlashcard through another set = %v, want no row", err)
	}
	if got := textOf(t, w, other[0]); got != before {
		t.Errorf("the card's front is %q, want %q", got, before)
	}
}

// Two cards added to an empty set at the same moment get two places: the
// second waits for the first's lock on the set, then sees its card.
func TestAddCardWaitsForTheSetLock(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	ctx := context.Background()
	set := testutil.NewFlashcardSet(t, pool, w.ws).ID

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	q := db.New(first)
	if _, err := q.LockFlashcardSet(ctx, db.LockFlashcardSetParams{ID: set, UserID: w.owner}); err != nil {
		t.Fatal(err)
	}

	type added struct {
		card db.Flashcard
		err  error
	}
	done := make(chan added, 1)
	go func() {
		c, err := w.repo.AddCard(ctx, set, w.editor, Card{Front: "Meiosis", Back: "Four cells."})
		done <- added{c, err}
	}()
	select {
	case a := <-done:
		t.Fatalf("AddCard did not wait for the set's lock: %+v, %v", a.card, a.err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := q.CreateFlashcard(ctx, db.CreateFlashcardParams{SetID: set, Front: "Mitosis", Back: "Two cells.", Position: 0}); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	a := <-done
	if a.err != nil || a.card.Position != 1 {
		t.Errorf("the second card = %+v, %v; want it at 1, after the first", a.card, a.err)
	}
}

// The resources that the AI reads: those of the workspace among the ids,
// by id, and the links of a workbench.
func TestListFiles(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	a := testutil.NewResource(t, w.conn, w.ws, "done").ID
	b := testutil.NewResource(t, w.conn, w.ws, "processing").ID
	other := testutil.NewResource(t, w.conn, testutil.NewWorkspace(t, w.conn, w.owner).ID, "done").ID
	files, err := w.repo.ListResourceFiles(ctx, w.ws, []int64{other, b, a, 1 << 60})
	if err != nil || len(files) != 2 || files[0].ID != a || files[1].ID != b || files[1].ExtractionStatus != "processing" || files[0].FilePath == "" {
		t.Errorf("ListResourceFiles = %+v, %v; want a and b, by id", files, err)
	}
	bench := testutil.NewWorkbench(t, w.conn, w.ws).ID
	if _, err := db.New(w.conn).LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: bench, ResourceIds: []int64{b}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}
	files, err = w.repo.ListWorkbenchFiles(ctx, bench)
	if err != nil || len(files) != 1 || files[0].ID != b {
		t.Errorf("ListWorkbenchFiles = %+v, %v; want b", files, err)
	}
	if _, err := w.repo.GetWorkbenchForUser(ctx, bench, w.outsider); err == nil {
		t.Error("the outsider found the workbench")
	}
}

// The rules of PART 5, through the service on the database: moves, deletes,
// adds and the set's routes, as each role may do them.
func TestCardsAndSetsThroughTheService(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	svc := NewService(w.repo, nil, nil, nil, Limits{}, slog.New(slog.DiscardHandler))
	set, ids := w.set(t, 7)
	order := func() []int64 {
		t.Helper()
		got, err := svc.Get(ctx, w.member, set)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, c := range got.Cards {
			out = append(out, c.ID)
		}
		return out
	}

	// Card 5 to the front, then card 0 to 999: the end.
	at := func(n int) *int { return &n }
	if _, err := svc.UpdateCard(ctx, w.editor, ids[5], UpdateCardRequest{Position: at(0)}); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), pick(ids, 5, 0, 1, 2, 3, 4, 6); !slices.Equal(got, want) {
		t.Errorf("after moving card 5 to 0: %v, want %v", got, want)
	}
	if _, err := svc.UpdateCard(ctx, w.editor, ids[0], UpdateCardRequest{Position: at(999)}); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), pick(ids, 5, 1, 2, 3, 4, 6, 0); !slices.Equal(got, want) {
		t.Errorf("after moving card 0 to 999: %v, want %v", got, want)
	}
	// A front that breaks a rule: 400, and nothing changes.
	empty := ""
	_, err := svc.UpdateCard(ctx, w.editor, ids[1], UpdateCardRequest{Front: &empty})
	wantError(t, err, http.StatusBadRequest, "Front must be 3 to 300 characters")
	// A delete: the others keep their order.
	if err := svc.DeleteCard(ctx, w.editor, ids[2]); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), pick(ids, 5, 1, 3, 4, 6, 0); !slices.Equal(got, want) {
		t.Errorf("after deleting card 2: %v, want %v", got, want)
	}
	// An added card goes at the end; the same front again is a 409.
	added, err := svc.AddCard(ctx, w.editor, set, AddCardRequest{Front: "Azərbaycanın paytaxtı?", Back: "Bakı"})
	if err != nil {
		t.Fatal(err)
	}
	if got := order(); got[len(got)-1] != added.ID {
		t.Errorf("the added card is not last: %v", got)
	}
	_, err = svc.AddCard(ctx, w.editor, set, AddCardRequest{Front: "azərbaycanın paytaxtı", Back: "Baki"})
	wantError(t, err, http.StatusConflict, "This set already has a card with the same front")

	// The set: PATCH {} is a 400, a member may read and not edit, the list
	// counts the cards, and a delete takes the cards with it.
	_, err = svc.UpdateSet(ctx, w.editor, set, UpdateSetRequest{})
	wantError(t, err, http.StatusBadRequest, "Nothing to update")
	title := "Week 2"
	_, err = svc.UpdateSet(ctx, w.member, set, UpdateSetRequest{Title: &title})
	wantError(t, err, http.StatusForbidden, "You don't have permission to do this")
	list, err := svc.List(ctx, w.member, w.ws)
	if err != nil || len(list) != 1 || list[0].CardCount != 7 {
		t.Errorf("List = %+v, %v; want the set with 7 cards", list, err)
	}
	if err := svc.DeleteSet(ctx, w.editor, set); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.order(t, set); len(got) != 0 {
		t.Errorf("%d cards left after the set's delete", len(got))
	}
	_, err = svc.Get(ctx, w.member, set)
	wantError(t, err, http.StatusNotFound, "Flashcard set not found")
}

// The 201st card through the service: 409, with the limit in its message.
func TestTheSetLimitThroughTheService(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	svc := NewService(w.repo, nil, nil, nil, Limits{}, slog.New(slog.DiscardHandler))
	set := testutil.NewFlashcardSet(t, w.conn, w.ws).ID
	if _, err := w.conn.Exec(ctx, `INSERT INTO flashcards (set_id, front, back, position)
		SELECT $1, 'Card ' || g, 'Back ' || g, g FROM generate_series(0, 198) g`, set); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddCard(ctx, w.editor, set, AddCardRequest{Front: "Card 199", Back: "The 200th."}); err != nil {
		t.Fatalf("the 200th card: %v", err)
	}
	_, err := svc.AddCard(ctx, w.editor, set, AddCardRequest{Front: "Card 200", Back: "The 201st."})
	wantError(t, err, http.StatusConflict, "This set has reached the limit of 200 cards")
}
