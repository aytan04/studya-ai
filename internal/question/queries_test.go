package question

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/questions.sql through the repository,
// on a real, migrated database. They run only when TEST_DATABASE_URL is set
// (make test-db sets it to DATABASE_URL).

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

// newUser creates a user, and returns their id.
func newUser(t *testing.T, q *db.Queries) int64 {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{
		Email: "integration-" + strings.ToLower(rand.Text()) + "@example.com",
		Name:  "Test user",
	})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// newWorkspace creates a workspace owned by ownerID, who is its first member.
func newWorkspace(t *testing.T, q *db.Queries, ownerID int64) int64 {
	t.Helper()
	ws, err := q.CreateWorkspace(context.Background(), db.CreateWorkspaceParams{Name: "Biology", OwnerID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	joinAs(t, q, ws.ID, ownerID, workspace.RoleOwner)
	return ws.ID
}

// joinAs adds the user to the workspace with role.
func joinAs(t *testing.T, q *db.Queries, workspaceID, userID int64, role workspace.Role) {
	t.Helper()
	if _, err := q.AddMember(context.Background(), db.AddMemberParams{WorkspaceID: workspaceID, UserID: userID, Role: string(role)}); err != nil {
		t.Fatal(err)
	}
}

// newWorkbench creates a workbench in the workspace.
func newWorkbench(t *testing.T, q *db.Queries, workspaceID, createdByID int64) int64 {
	t.Helper()
	w, err := q.CreateWorkbench(context.Background(), db.CreateWorkbenchParams{WorkspaceID: workspaceID, Name: "Cells", CreatedByID: createdByID})
	if err != nil {
		t.Fatal(err)
	}
	return w.ID
}

// newResource inserts a resource of the workspace with this extraction
// status, and a Gemini copy when withCopy.
func newResource(t *testing.T, conn db.DBTX, workspaceID int64, status string, withCopy bool) int64 {
	t.Helper()
	var name, uri *string
	var expires *time.Time
	if withCopy {
		n, u, e := "files/abc-123", "https://gemini.test/v1/files/abc-123", time.Now().Add(40*time.Hour).UTC().Truncate(time.Microsecond)
		name, uri, expires = &n, &u, &e
	}
	var id int64
	err := conn.QueryRow(context.Background(), `INSERT INTO resources
		(workspace_id, original_name, file_path, mime_type, size_bytes, extraction_status, gemini_file_name, gemini_file_uri, gemini_expires_at)
		VALUES ($1, 'notes.pdf', '12/notes.pdf', 'application/pdf', 2048, $2, $3, $4, $5) RETURNING id`,
		workspaceID, status, name, uri, expires).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// link links the resource to the workbench.
func link(t *testing.T, conn db.DBTX, workbenchID, resourceID int64) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), "INSERT INTO workbench_resources (workbench_id, resource_id) VALUES ($1, $2)", workbenchID, resourceID); err != nil {
		t.Fatal(err)
	}
}

// world is a workspace with an owner, an editor and a member, and a
// workbench in it; the outsider has a workspace of their own. Everything is
// in a transaction that the test rolls back.
type world struct {
	tx                              pgx.Tx
	q                               *db.Queries
	repo                            Repository
	owner, editor, member, outsider int64
	ws, wb                          int64
}

func newWorld(t *testing.T) world {
	t.Helper()
	tx := testTx(t)
	q := db.New(tx)
	w := world{tx: tx, q: q, repo: NewRepository(tx), owner: newUser(t, q), editor: newUser(t, q), member: newUser(t, q), outsider: newUser(t, q)}
	w.ws = newWorkspace(t, q, w.owner)
	joinAs(t, q, w.ws, w.editor, workspace.RoleEditor)
	joinAs(t, q, w.ws, w.member, workspace.RoleMember)
	newWorkspace(t, q, w.outsider)
	w.wb = newWorkbench(t, q, w.ws, w.owner)
	return w
}

// threeQuestions are questions as Normalize leaves them, one of each type.
var threeQuestions = []Question{
	{Type: MultipleChoice, Difficulty: "easy", Text: "Which process makes two cells?",
		Options: []string{"Mitosis", "Osmosis", "Fission", "Meiosis"}, CorrectAnswer: "Mitosis", Explanation: "Chapter 1."},
	{Type: TrueFalse, Difficulty: "medium", Text: "Cells have walls.", Options: []string{"True", "False"}, CorrectAnswer: "False"},
	{Type: ShortAnswer, Difficulty: "hard", Text: "What holds the DNA?", Options: []string{}, CorrectAnswer: "The nucleus",
		Explanation: "Chapter 3."},
}

// ListQuestionTexts gives the texts of the workbench's questions, newest
// first, and none of another workbench's.
func TestListTextsWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if _, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.owner, threeQuestions); err != nil {
		t.Fatal(err)
	}
	other := newWorkbench(t, w.q, w.ws, w.owner)
	if _, err := w.repo.CreateMany(ctx, other, w.ws, w.owner, []Question{{Type: ShortAnswer, Difficulty: "easy",
		Text: "What is a ribosome made of?", Options: []string{}, CorrectAnswer: "RNA"}}); err != nil {
		t.Fatal(err)
	}
	texts, err := w.repo.ListTexts(ctx, w.wb)
	want := []string{"What holds the DNA?", "Cells have walls.", "Which process makes two cells?"}
	if err != nil || !slices.Equal(texts, want) {
		t.Errorf("ListTexts = %q, %v; want %q", texts, err, want)
	}
	if texts, err := w.repo.ListTexts(ctx, newWorkbench(t, w.q, w.ws, w.owner)); err != nil || len(texts) != 0 {
		t.Errorf("a workbench without questions: %q, %v", texts, err)
	}
}

// ListWorkbenchFilesForAI gives the linked files, by id, with all that
// EnsureGeminiFile needs; files that are not linked, or linked to another
// workbench, stay out.
func TestListFilesForAIWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	withCopy := newResource(t, w.tx, w.ws, "done", true)
	pending := newResource(t, w.tx, w.ws, "pending", false)
	failed := newResource(t, w.tx, w.ws, "failed", false)
	newResource(t, w.tx, w.ws, "done", true) // not linked
	other := newWorkbench(t, w.q, w.ws, w.owner)
	elsewhere := newResource(t, w.tx, w.ws, "done", false)
	for _, id := range []int64{failed, withCopy, pending} {
		link(t, w.tx, w.wb, id)
	}
	link(t, w.tx, other, elsewhere)

	files, err := w.repo.ListFilesForAI(ctx, w.wb)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, f := range files {
		ids = append(ids, f.ID)
	}
	if want := []int64{withCopy, pending, failed}; !slices.Equal(ids, want) {
		t.Fatalf("files %v, want %v by id", ids, want)
	}
	// The same as GetResourceForProcessing gives, which EnsureGeminiFile reads.
	for _, f := range files {
		row, err := w.q.GetResourceForProcessing(ctx, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := resource.Resource(row); !sameResource(got, f) {
			t.Errorf("resource %d: %+v, want %+v", f.ID, f, got)
		}
	}
	if f := files[0]; f.GeminiFileUri == nil || *f.GeminiFileUri != "https://gemini.test/v1/files/abc-123" || f.ExtractionStatus != "done" ||
		f.FilePath != "12/notes.pdf" || f.MimeType != "application/pdf" || f.SizeBytes != 2048 || f.WorkspaceID != w.ws {
		t.Errorf("the file with a copy: %+v", f)
	}
	if files, err := w.repo.ListFilesForAI(ctx, newWorkbench(t, w.q, w.ws, w.owner)); err != nil || len(files) != 0 {
		t.Errorf("a workbench without files: %v, %v", files, err)
	}
}

// sameResource compares two resources, their pointers by value.
func sameResource(a, b resource.Resource) bool {
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	sameTime := (a.GeminiExpiresAt == nil) == (b.GeminiExpiresAt == nil) &&
		(a.GeminiExpiresAt == nil || a.GeminiExpiresAt.Equal(*b.GeminiExpiresAt))
	return a.ID == b.ID && a.WorkspaceID == b.WorkspaceID && a.FilePath == b.FilePath && a.MimeType == b.MimeType &&
		a.SizeBytes == b.SizeBytes && a.ExtractionStatus == b.ExtractionStatus && str(a.GeminiFileName) == str(b.GeminiFileName) &&
		str(a.GeminiFileUri) == str(b.GeminiFileUri) && sameTime
}

// CreateMany saves the questions in their order, options as a JSON list; List
// gives them back in that order.
func TestCreateManyWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rows, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.editor, threeQuestions)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].ID >= rows[1].ID || rows[1].ID >= rows[2].ID {
		t.Fatalf("rows %+v, want 3 with growing ids", rows)
	}
	for i, r := range rows {
		want := threeQuestions[i]
		if r.WorkbenchID != w.wb || r.Type != string(want.Type) || r.Difficulty != want.Difficulty || r.Text != want.Text ||
			!slices.Equal(OptionsOf(r.Options), want.Options) || r.CorrectAnswer != want.CorrectAnswer || r.Explanation != want.Explanation {
			t.Errorf("row %d = %+v, want %+v", i, r, want)
		}
	}
	var options []string
	if err := w.tx.QueryRow(ctx, "SELECT array_agg(options::text ORDER BY id) FROM questions WHERE workbench_id = $1", w.wb).Scan(&options); err != nil {
		t.Fatal(err)
	}
	if want := []string{`["Mitosis", "Osmosis", "Fission", "Meiosis"]`, `["True", "False"]`, `[]`}; !slices.Equal(options, want) {
		t.Errorf("options %q, want %q", options, want)
	}

	list, err := w.repo.List(ctx, w.wb)
	if err != nil || len(list) != 3 || list[0].ID != rows[0].ID || list[2].ID != rows[2].ID {
		t.Errorf("List = %+v, %v; want the 3, in order", list, err)
	}
	if list, err := w.repo.List(ctx, newWorkbench(t, w.q, w.ws, w.owner)); err != nil || list == nil || len(list) != 0 {
		t.Errorf("List of a workbench without questions = %#v, %v; want []", list, err)
	}
}

// LockWorkbench checks the role again, in SQL: a member, an outsider, the
// wrong workspace and a deleted workbench save nothing.
func TestCreateManyChecksTheRoleInSQLWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gone := newWorkbench(t, w.q, w.ws, w.owner)
	if _, err := w.tx.Exec(ctx, "DELETE FROM workbenches WHERE id = $1", gone); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                     string
		workbenchID, workspaceID int64
		userID                   int64
	}{
		{"a member", w.wb, w.ws, w.member},
		{"an outsider", w.wb, w.ws, w.outsider},
		{"the wrong workspace", w.wb, w.ws + 1000, w.owner},
		{"a deleted workbench", gone, w.ws, w.owner},
	}
	for _, tt := range tests {
		if _, err := w.repo.CreateMany(ctx, tt.workbenchID, tt.workspaceID, tt.userID, threeQuestions); !errors.Is(err, workbench.ErrNotFound) {
			t.Errorf("%s: err = %v, want workbench.ErrNotFound", tt.name, err)
		}
	}
	var n int
	if err := w.tx.QueryRow(ctx, "SELECT count(*) FROM questions WHERE workbench_id = $1", w.wb).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d questions saved (%v), want none", n, err)
	}
}

// All or nothing, on the real pool (a test transaction's savepoint would
// hide a question saved outside CreateMany's transaction): when the second
// insert fails, the first is undone too.
func TestCreateManyIsAllOrNothingWithPostgres(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	q := db.New(pool)
	owner := newUser(t, q)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", owner) })
	ws := newWorkspace(t, q, owner)
	wb := newWorkbench(t, q, ws, owner)

	bad := slices.Clone(threeQuestions)
	bad[1].Type = "essay" // the questions table's CHECK refuses it
	if _, err := NewRepository(pool).CreateMany(ctx, wb, ws, owner, bad); err == nil {
		t.Fatal("CreateMany saved a question of an unknown type")
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM questions WHERE workbench_id = $1", wb).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d questions left (%v), want none: the first insert must be undone", n, err)
	}
}

// GetQuestionForUser finds a question with its workspace and the user's
// role; for an outsider, or an id that does not exist, it is ErrNotFound.
func TestGetForUserWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rows, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.owner, threeQuestions[:1])
	if err != nil {
		t.Fatal(err)
	}
	id := rows[0].ID
	for userID, role := range map[int64]string{w.owner: "owner", w.editor: "editor", w.member: "member"} {
		got, err := w.repo.GetForUser(ctx, id, userID)
		if err != nil || got.Role != role || got.WorkspaceID != w.ws || got.WorkbenchID != w.wb || got.Text != threeQuestions[0].Text {
			t.Errorf("as %s: %+v, %v", role, got, err)
		}
	}
	for name, tt := range map[string]struct{ id, userID int64 }{
		"an outsider":                  {id, w.outsider},
		"a question that is not there": {id + 1000, w.owner},
	} {
		if _, err := w.repo.GetForUser(ctx, tt.id, tt.userID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
}

// UpdateQuestion and DeleteQuestion check the role again, in SQL: a member's
// or an outsider's write finds nothing, and the question stays as it was.
func TestUpdateAndDeleteCheckTheRoleInSQLWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rows, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.owner, threeQuestions[:1])
	if err != nil {
		t.Fatal(err)
	}
	id := rows[0].ID
	changed := Question{Type: TrueFalse, Difficulty: "hard", Text: "Mitosis makes two cells.", Options: []string{"True", "False"}, CorrectAnswer: "True"}

	for _, userID := range []int64{w.member, w.outsider} {
		if _, err := w.repo.Update(ctx, id, userID, changed); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d's update: err = %v, want ErrNotFound", userID, err)
		}
		if err := w.repo.Delete(ctx, id, userID); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d's delete: err = %v, want ErrNotFound", userID, err)
		}
	}
	if got, err := w.repo.GetForUser(ctx, id, w.owner); err != nil || got.Text != threeQuestions[0].Text {
		t.Fatalf("after the refused writes: %+v, %v; want the question as it was", got, err)
	}

	updated, err := w.repo.Update(ctx, id, w.editor, changed)
	if err != nil || updated.Type != "true_false" || updated.Difficulty != "hard" || updated.Text != changed.Text ||
		!slices.Equal(OptionsOf(updated.Options), []string{"True", "False"}) || updated.CorrectAnswer != "True" || updated.Explanation != "" {
		t.Errorf("the editor's update: %+v, %v", updated, err)
	}
	if _, err := w.repo.Update(ctx, id+1000, w.editor, changed); !errors.Is(err, ErrNotFound) {
		t.Errorf("an update of a question that is not there: err = %v, want ErrNotFound", err)
	}
}

// Deleting a question takes it out of its quizzes, which stay.
func TestDeleteWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rows, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.owner, threeQuestions)
	if err != nil {
		t.Fatal(err)
	}
	var quiz int64
	if err := w.tx.QueryRow(ctx, "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Week 1') RETURNING id", w.ws).Scan(&quiz); err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		if _, err := w.tx.Exec(ctx, "INSERT INTO quiz_questions (quiz_id, question_id, position) VALUES ($1, $2, $3)", quiz, r.ID, i); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.repo.Delete(ctx, rows[0].ID, w.editor); err != nil {
		t.Fatal(err)
	}
	if err := w.repo.Delete(ctx, rows[0].ID, w.editor); !errors.Is(err, ErrNotFound) {
		t.Errorf("a second delete: err = %v, want ErrNotFound", err)
	}
	var inQuiz, quizzes int
	if err := w.tx.QueryRow(ctx, "SELECT (SELECT count(*) FROM quiz_questions WHERE quiz_id = $1), (SELECT count(*) FROM quizzes WHERE id = $1)", quiz).
		Scan(&inQuiz, &quizzes); err != nil || inQuiz != 2 || quizzes != 1 {
		t.Errorf("the quiz holds %d questions, %d quizzes (%v); want 2, and the quiz kept", inQuiz, quizzes, err)
	}
}

// committedUser creates a user on the pool, for real, and deletes them when
// the test ends: their workspaces, and all in them, go with them (ON DELETE
// CASCADE).
func committedUser(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id := newUser(t, db.New(pool))
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	return id
}

// ReplaceQuestion writes a regenerated question in place: the same id, which
// a quiz keeps. Only the editor and the owner may, and only with the
// updated_at of the question as it is: once it has changed (an edit, or the
// replace itself), the old updated_at finds nothing, and the change stays.
// On the real pool: in one test transaction now() never moves, so neither
// would updated_at.
func TestReplaceWithPostgres(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	q := db.New(pool)
	owner, editor, member, outsider := committedUser(t, pool), committedUser(t, pool), committedUser(t, pool), committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	joinAs(t, q, ws, editor, workspace.RoleEditor)
	joinAs(t, q, ws, member, workspace.RoleMember)
	newWorkspace(t, q, outsider)
	wb := newWorkbench(t, q, ws, owner)
	repo := NewRepository(pool)
	created, err := repo.CreateMany(ctx, wb, ws, owner, threeQuestions[:1])
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	var quiz int64
	if err := pool.QueryRow(ctx, "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Week 1') RETURNING id", ws).Scan(&quiz); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO quiz_questions (quiz_id, question_id, position) VALUES ($1, $2, 0)", quiz, id); err != nil {
		t.Fatal(err)
	}
	read, err := repo.GetForUser(ctx, id, editor)
	if err != nil {
		t.Fatal(err)
	}
	fresh := Question{Type: TrueFalse, Difficulty: "hard", Text: "Mitoz iki hüceyrə yaradır.", Options: []string{"True", "False"},
		CorrectAnswer: "True", Explanation: "İkinci fəsil."}

	for name, tt := range map[string]struct {
		userID    int64
		updatedAt time.Time
	}{
		"a member":          {member, read.UpdatedAt},
		"an outsider":       {outsider, read.UpdatedAt},
		"another updatedAt": {editor, read.UpdatedAt.Add(-time.Microsecond)},
	} {
		if _, err := repo.Replace(ctx, id, tt.userID, tt.updatedAt, fresh); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
	if got, err := repo.GetForUser(ctx, id, owner); err != nil || got.Text != threeQuestions[0].Text || !got.UpdatedAt.Equal(read.UpdatedAt) {
		t.Fatalf("after the refused replaces: %+v, %v; want the question as it was", got, err)
	}

	replaced, err := repo.Replace(ctx, id, editor, read.UpdatedAt, fresh)
	if err != nil || replaced.ID != id || replaced.WorkbenchID != wb || replaced.Type != "true_false" || replaced.Difficulty != "hard" ||
		replaced.Text != fresh.Text || !slices.Equal(OptionsOf(replaced.Options), fresh.Options) || replaced.CorrectAnswer != "True" ||
		replaced.Explanation != fresh.Explanation || !replaced.CreatedAt.Equal(created[0].CreatedAt) || !replaced.UpdatedAt.After(read.UpdatedAt) {
		t.Fatalf("the editor's replace: %+v, %v", replaced, err)
	}
	if _, err := repo.Replace(ctx, id, editor, read.UpdatedAt, threeQuestions[2]); !errors.Is(err, ErrNotFound) {
		t.Errorf("a second replace with the first updatedAt: err = %v, want ErrNotFound", err)
	}

	// An edit between the read and the replace wins.
	before, err := repo.GetForUser(ctx, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(ctx, id, owner, threeQuestions[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Replace(ctx, id, owner, before.UpdatedAt, fresh); !errors.Is(err, ErrNotFound) {
		t.Errorf("a replace after an edit: err = %v, want ErrNotFound", err)
	}
	if got, err := repo.GetForUser(ctx, id, owner); err != nil || got.Text != threeQuestions[2].Text {
		t.Errorf("after the edit: %q, %v; want the edit kept", got.Text, err)
	}

	var inQuiz int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM quiz_questions WHERE quiz_id = $1 AND question_id = $2", quiz, id).Scan(&inQuiz); err != nil || inQuiz != 1 {
		t.Errorf("the quiz holds the question %d times (%v), want once: the id stays", inQuiz, err)
	}
}

// GetWorkbenchForExport finds the workbench with its workspace's name and
// the user's role; for an outsider, or an id that is not there, it is
// workbench.ErrNotFound.
func TestGetWorkbenchForExportWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for userID, role := range map[int64]string{w.owner: "owner", w.editor: "editor", w.member: "member"} {
		got, err := w.repo.GetWorkbenchForExport(ctx, w.wb, userID)
		if err != nil || got.ID != w.wb || got.Name != "Cells" || got.WorkspaceName != "Biology" || got.Role != role {
			t.Errorf("as %s: %+v, %v", role, got, err)
		}
	}
	for name, tt := range map[string]struct{ id, userID int64 }{
		"an outsider":                   {w.wb, w.outsider},
		"a workbench that is not there": {w.wb + 1000, w.owner},
	} {
		if _, err := w.repo.GetWorkbenchForExport(ctx, tt.id, tt.userID); !errors.Is(err, workbench.ErrNotFound) {
			t.Errorf("%s: err = %v, want workbench.ErrNotFound", name, err)
		}
	}
}

// ListQuestionsForExport gives the workbench's first questions, oldest first,
// at most limit, each row with how many the workbench has; none of another
// workbench's.
func TestListForExportWithPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	created, err := w.repo.CreateMany(ctx, w.wb, w.ws, w.owner, threeQuestions)
	if err != nil {
		t.Fatal(err)
	}
	other := newWorkbench(t, w.q, w.ws, w.owner)
	if _, err := w.repo.CreateMany(ctx, other, w.ws, w.owner, threeQuestions[:1]); err != nil {
		t.Fatal(err)
	}

	rows, err := w.repo.ListForExport(ctx, w.wb, 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ListForExport(2) = %d rows, %v; want 2", len(rows), err)
	}
	for i, row := range rows {
		if row.ID != created[i].ID || row.Text != threeQuestions[i].Text || row.Total != 3 ||
			!slices.Equal(OptionsOf(row.Options), threeQuestions[i].Options) {
			t.Errorf("row %d = %+v, want question %d of 3", i, row, i+1)
		}
	}
	if rows, err := w.repo.ListForExport(ctx, w.wb, 500); err != nil || len(rows) != 3 || rows[2].ID != created[2].ID || rows[2].Total != 3 {
		t.Errorf("ListForExport(500) = %d rows, %v; want all 3", len(rows), err)
	}
	empty := newWorkbench(t, w.q, w.ws, w.owner)
	if rows, err := w.repo.ListForExport(ctx, empty, 500); err != nil || len(rows) != 0 {
		t.Errorf("an empty workbench: %d rows, %v; want none", len(rows), err)
	}
}
