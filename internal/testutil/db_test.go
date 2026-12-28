package testutil

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/db"
)

// These tests run only when TEST_DATABASE_URL is set, like every test that
// calls DB or Tx. A test that checks what is left after a test runs that
// test as a subtest, and looks once it has ended.

// count runs a SELECT count(*) and returns the count.
func count(t *testing.T, conn db.DBTX, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// DB skips a test without TEST_DATABASE_URL, and says how to set it.
func TestDBSkipsWithoutTheURL(t *testing.T) {
	t.Setenv("TEST_DATABASE_URL", "")
	f := try(t, func(tb testing.TB) { DB(tb) })
	if !f.skipped || f.failed || !strings.Contains(f.message, "TEST_DATABASE_URL is not set") {
		t.Errorf("skipped %v, failed %v, with %q; want a skip", f.skipped, f.failed, f.message)
	}
}

// Every test of the package gets the same pool.
func TestDBIsOnePool(t *testing.T) {
	first, second := DB(t), DB(t)
	if first != second {
		t.Error("two calls of DB gave two pools")
	}
}

// The pool closes a connection that has been idle for 2 seconds: the tests
// of many packages run at the same time, and Postgres takes only 100
// connections in all. It counts every connection, idle or not: its health
// check takes the idle ones out for a moment.
func TestDBClosesIdleConnections(t *testing.T) {
	pool := DB(t)
	var conns []*pgxpool.Conn
	for range 3 {
		c, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	for _, c := range conns {
		c.Release()
	}
	deadline := time.Now().Add(6 * time.Second)
	for pool.Stat().TotalConns() > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("after 6 seconds, the pool still has %d connections, all idle", pool.Stat().TotalConns())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Tx is rolled back when the test ends: the transaction is closed, and what
// was made in it was never committed.
func TestTxIsRolledBack(t *testing.T) {
	pool := DB(t)
	var tx pgx.Tx
	var id int64
	t.Run("the test", func(t *testing.T) {
		tx = Tx(t)
		id = NewUser(t, tx).ID
		if n := count(t, tx, "SELECT count(*) FROM users WHERE id = $1", id); n != 1 {
			t.Fatalf("in the transaction: %d users, want 1", n)
		}
	})
	if _, err := tx.Exec(context.Background(), "SELECT 1"); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("after the test, the transaction answered %v, want pgx.ErrTxClosed", err)
	}
	if n := count(t, pool, "SELECT count(*) FROM users WHERE id = $1", id); n != 0 {
		t.Errorf("after the test: %d users, want 0: the transaction was committed", n)
	}
}

// On the pool, the rows are committed, so other sessions see them; and
// they are all gone once the test ends, because NewUser's user is deleted.
func TestNewUserIsDeletedWhenTheTestEnds(t *testing.T) {
	pool := DB(t)
	type row struct {
		table string
		id    int64
	}
	var made []row
	t.Cleanup(func() { // only if the test below fails: leave nothing behind
		for _, r := range made {
			_, _ = pool.Exec(context.Background(), "DELETE FROM "+r.table+" WHERE id = $1", r.id)
		}
	})
	t.Run("the test", func(t *testing.T) {
		u := NewUser(t, pool)
		ws := NewWorkspace(t, pool, u.ID)
		wb := NewWorkbench(t, pool, ws.ID)
		member := AddMember(t, pool, ws.ID, NewUser(t, pool).ID, "member")
		question := NewQuestion(t, pool, wb.ID, "short_answer")
		quiz := NewQuiz(t, pool, ws.ID, []int64{question.ID})
		set := NewFlashcardSet(t, pool, ws.ID)
		chat := NewChat(t, pool, wb.ID, member.UserID)
		made = []row{
			{"users", u.ID},
			{"users", member.UserID},
			{"workspaces", ws.ID},
			{"workspace_members", member.ID},
			{"workbenches", wb.ID},
			{"resources", NewResource(t, pool, ws.ID, "done").ID},
			{"questions", question.ID},
			{"quizzes", quiz.ID},
			{"quiz_attempts", NewAttempt(t, pool, quiz.ID, member.UserID).ID},
			{"flashcard_sets", set.ID},
			{"flashcards", NewFlashcard(t, pool, set.ID).ID},
			{"chats", chat.ID},
			{"messages", NewMessage(t, pool, chat.ID).ID},
		}
		for _, r := range made {
			if n := count(t, pool, "SELECT count(*) FROM "+r.table+" WHERE id = $1", r.id); n != 1 {
				t.Fatalf("during the test: %d rows of %s with id %d, want 1", n, r.table, r.id)
			}
		}
	})
	for _, r := range made {
		if n := count(t, pool, "SELECT count(*) FROM "+r.table+" WHERE id = $1", r.id); n != 0 {
			t.Errorf("after the test: %d rows of %s with id %d, want 0", n, r.table, r.id)
		}
	}
}

// DeleteUserAtEnd deletes a user that a request made, by their email, in
// any case.
func TestDeleteUserAtEnd(t *testing.T) {
	pool := DB(t)
	email := Email()
	t.Cleanup(func() { // only if the test below fails
		_, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE lower(email) = $1", email)
	})
	t.Run("the test", func(t *testing.T) {
		// Made as POST /auth/register would make them, with the email as typed.
		if _, err := pool.Exec(context.Background(), "INSERT INTO users (email, name) VALUES ($1, 'Registered')", strings.ToUpper(email)); err != nil {
			t.Fatal(err)
		}
		DeleteUserAtEnd(t, email)
	})
	if n := count(t, pool, "SELECT count(*) FROM users WHERE lower(email) = $1", email); n != 0 {
		t.Errorf("after the test: %d users with the email, want 0", n)
	}
}

// The factories make rows as the app makes them: the app's own queries find
// them, with the roles and the defaults that the factories promise.
func TestFactoriesMakeRowsTheAppReads(t *testing.T) {
	tx := Tx(t)
	q := db.New(tx)
	ctx := context.Background()

	owner := NewUser(t, tx)
	ana := NewUser(t, tx, func(u *db.User) { u.Name = "Ana" })
	if !strings.HasPrefix(owner.Email, "integration-") || !strings.HasSuffix(owner.Email, "@example.com") ||
		owner.Email == ana.Email || owner.Name != "Test user" || ana.Name != "Ana" || owner.PasswordHash != nil || owner.CreatedAt.IsZero() {
		t.Errorf("the users: %+v and %+v", owner, ana)
	}

	ws := NewWorkspace(t, tx, owner.ID)
	m := AddMember(t, tx, ws.ID, ana.ID, "editor")
	if ws.Name != "Biology" || ws.OwnerID != owner.ID || m.WorkspaceID != ws.ID || m.UserID != ana.ID || m.Role != "editor" {
		t.Errorf("the workspace %+v, the member %+v", ws, m)
	}
	for user, want := range map[int64]string{owner.ID: "owner", ana.ID: "editor"} {
		if role, err := q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: ws.ID, UserID: user}); err != nil || role != want {
			t.Errorf("GetMembership of user %d: %q, %v; want %q", user, role, err, want)
		}
	}

	wb := NewWorkbench(t, tx, ws.ID)
	got, err := q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: wb.ID, UserID: ana.ID})
	if err != nil || got.Name != "Cells" || got.Role != "editor" || wb.WorkspaceID != ws.ID || wb.CreatedByID != nil {
		t.Errorf("GetWorkbenchForUser: %+v, %v; the workbench %+v", got, err, wb)
	}

	r := NewResource(t, tx, ws.ID, "pending")
	list, err := q.ListResources(ctx, ws.ID)
	if err != nil || len(list) != 1 || list[0].ID != r.ID || list[0].OriginalName != "cells.pdf" || list[0].ExtractionStatus != "pending" {
		t.Errorf("ListResources: %+v, %v; want the resource", list, err)
	}
	if !strings.HasPrefix(r.FilePath, strconv.FormatInt(ws.ID, 10)+"/") || !strings.HasSuffix(r.FilePath, ".pdf") ||
		r.MimeType != "application/pdf" || r.SizeBytes != 2048 || r.UploadedByID != nil || r.ContentHtml != nil || r.GeminiFileName != nil {
		t.Errorf("the resource: %+v", r)
	}

	// Each type gets the options and the answer the app stores for it.
	for _, tt := range []struct {
		typ     string
		options []string
		answer  string
	}{
		{"multiple_choice", []string{"Mitosis", "Meiosis", "Osmosis", "Fission"}, "Mitosis"},
		{"true_false", []string{"True", "False"}, "True"},
		{"short_answer", []string{}, "By mitosis"},
	} {
		question := NewQuestion(t, tx, wb.ID, tt.typ)
		var options []string
		if err := json.Unmarshal(question.Options, &options); err != nil {
			t.Fatal(err)
		}
		if question.Type != tt.typ || question.Difficulty != "medium" || !slices.Equal(options, tt.options) ||
			question.CorrectAnswer != tt.answer || question.Text == "" || question.WorkbenchID != wb.ID {
			t.Errorf("%s: got %+v", tt.typ, question)
		}
	}
	questions, err := q.ListQuestions(ctx, wb.ID)
	if err != nil || len(questions) != 3 {
		t.Fatalf("ListQuestions: %d questions, %v; want 3", len(questions), err)
	}
	texts := map[string]bool{}
	for _, question := range questions {
		texts[question.Text] = true
	}
	if len(texts) != 3 {
		t.Errorf("the questions repeat each other: %+v", questions)
	}

	// The quiz holds the questions in the order given, from position 1.
	quiz := NewQuiz(t, tx, ws.ID, []int64{questions[2].ID, questions[0].ID})
	inQuiz, err := q.ListQuizQuestions(ctx, quiz.ID)
	if err != nil || len(inQuiz) != 2 || inQuiz[0].ID != questions[2].ID || inQuiz[0].Position != 1 ||
		inQuiz[1].ID != questions[0].ID || inQuiz[1].Position != 2 {
		t.Errorf("ListQuizQuestions: %+v, %v; want questions %d and %d at positions 1 and 2", inQuiz, err, questions[2].ID, questions[0].ID)
	}
	if quiz.Title != "Week 1 quiz" || quiz.WorkspaceID != ws.ID || quiz.CreatedByID != nil || quiz.CreatedAt.IsZero() {
		t.Errorf("the quiz: %+v", quiz)
	}
	attempt := NewAttempt(t, tx, quiz.ID, ana.ID, func(a *db.QuizAttempt) { a.Score, a.Total, a.Percentage = 1, 2, 50 })
	quizzes, err := q.ListQuizzes(ctx, db.ListQuizzesParams{WorkspaceID: ws.ID, UserID: ana.ID})
	if err != nil || len(quizzes) != 1 || quizzes[0].ID != quiz.ID || quizzes[0].QuestionCount != 2 ||
		quizzes[0].MyAttemptCount != 1 || quizzes[0].MyBestPercentage != 50 {
		t.Errorf("ListQuizzes: %+v, %v; want the quiz, with 2 questions and Ana's attempt", quizzes, err)
	}
	if attempt.QuizID != quiz.ID || attempt.UserID != ana.ID || attempt.Score != 1 || attempt.Total != 2 || attempt.SubmittedAt.IsZero() {
		t.Errorf("the attempt: %+v", attempt)
	}

	// An answer copies its question; a change function may set the rest.
	right := NewAttemptAnswer(t, tx, attempt.ID, questions[2].ID)
	skipped := NewAttemptAnswer(t, tx, attempt.ID, questions[0].ID, func(a *db.AttemptAnswer) {
		a.Position, a.Answer, a.Answered, a.IsCorrect = 2, "", false, false
	})
	stored, err := q.ListAttemptAnswers(ctx, attempt.ID)
	if err != nil || len(stored) != 2 || stored[0].ID != right.ID || stored[1].ID != skipped.ID {
		t.Fatalf("ListAttemptAnswers: %+v, %v; want the two answers in order", stored, err)
	}
	if a := stored[0]; a.QuestionID == nil || *a.QuestionID != questions[2].ID || a.QuestionText != questions[2].Text ||
		a.QuestionType != "short_answer" || a.CorrectAnswer != "By mitosis" || a.Answer != "By mitosis" || !a.Answered || !a.IsCorrect || a.Position != 1 {
		t.Errorf("the right answer: %+v", a)
	}
	if a := stored[1]; a.QuestionType != "multiple_choice" || a.Answer != "" || a.Answered || a.IsCorrect || a.Position != 2 ||
		string(a.QuestionOptions) != `["Mitosis", "Meiosis", "Osmosis", "Fission"]` {
		t.Errorf("the skipped answer: %+v (options %s)", a, a.QuestionOptions)
	}
}

// Every extraction status makes a row; a "processing" one has a start time.
func TestNewResourceTakesEveryStatus(t *testing.T) {
	tx := Tx(t)
	ws := NewWorkspace(t, tx, NewUser(t, tx).ID)
	for _, status := range []string{"pending", "processing", "done", "failed", "skipped"} {
		r := NewResource(t, tx, ws.ID, status)
		if r.ExtractionStatus != status || (r.ProcessingStartedAt != nil) != (status == "processing") {
			t.Errorf("%s: got %+v", status, r)
		}
	}
}

// A change function may set any column, a time too; the row comes back as
// the database stored it.
func TestChangeSetsTheColumns(t *testing.T) {
	tx := Tx(t)
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Microsecond) // Postgres keeps microseconds
	u := NewUser(t, tx, func(u *db.User) { u.CreatedAt, u.UpdatedAt = hourAgo, hourAgo })
	ws := NewWorkspace(t, tx, u.ID, func(ws *db.Workspace) { ws.Name, ws.UpdatedAt = "Genetics", hourAgo })
	wb := NewWorkbench(t, tx, ws.ID, func(wb *db.Workbench) { wb.Name, wb.CreatedByID = "Genes", &u.ID })
	html, gemini := "<p>Cells</p>", "files/abc"
	r := NewResource(t, tx, ws.ID, "done", func(r *db.Resource) {
		r.OriginalName, r.ContentHtml, r.GeminiFileName, r.UploadedByID, r.CreatedAt = "genes.pdf", &html, &gemini, &u.ID, hourAgo
	})
	question := NewQuestion(t, tx, wb.ID, "short_answer", func(q *db.Question) { q.Text, q.Difficulty = "What is a gene?", "hard" })

	if !u.CreatedAt.Equal(hourAgo) || !u.UpdatedAt.Equal(hourAgo) {
		t.Errorf("the user's times: %v, %v; want %v", u.CreatedAt, u.UpdatedAt, hourAgo)
	}
	if ws.Name != "Genetics" || !ws.UpdatedAt.Equal(hourAgo) || !ws.CreatedAt.After(hourAgo) {
		t.Errorf("the workspace: %+v; want Genetics, updated an hour ago, created now", ws)
	}
	if wb.Name != "Genes" || wb.CreatedByID == nil || *wb.CreatedByID != u.ID {
		t.Errorf("the workbench: %+v", wb)
	}
	var stored struct {
		name, html, gemini string
		by                 int64
		at                 time.Time
	}
	if err := tx.QueryRow(context.Background(), "SELECT original_name, content_html, gemini_file_name, uploaded_by_id, created_at FROM resources WHERE id = $1", r.ID).
		Scan(&stored.name, &stored.html, &stored.gemini, &stored.by, &stored.at); err != nil {
		t.Fatal(err)
	}
	if stored.name != "genes.pdf" || stored.html != html || stored.gemini != gemini || stored.by != u.ID || !stored.at.Equal(hourAgo) {
		t.Errorf("the resource as stored: %+v", stored)
	}
	if question.Text != "What is a gene?" || question.Difficulty != "hard" {
		t.Errorf("the question: %+v", question)
	}
}

// WithPassword's hash is weak, but the app's own check takes it.
func TestWithPasswordSignsIn(t *testing.T) {
	u := NewUser(t, Tx(t), WithPassword("correct horse"))
	if u.PasswordHash == nil {
		t.Fatal("no password hash")
	}
	for password, want := range map[string]bool{"correct horse": true, "wrong horse": false} {
		if ok, err := auth.CheckPassword(password, *u.PasswordHash); err != nil || ok != want {
			t.Errorf("auth.CheckPassword(%q) = %v, %v; want %v", password, ok, err, want)
		}
	}
}

// A row that the database refuses fails the test, and the message names the
// factory. Each case has a transaction of its own: after an error, Postgres
// refuses every other statement in the transaction.
func TestFactoriesFailOnARowTheDatabaseRefuses(t *testing.T) {
	for _, tt := range []struct {
		factory string
		make    func(tb testing.TB, tx pgx.Tx)
	}{
		{"testutil.NewUser", func(tb testing.TB, tx pgx.Tx) {
			u := NewUser(tb, tx)
			NewUser(tb, tx, func(other *db.User) { other.Email = strings.ToUpper(u.Email) }) // the same email
		}},
		{"testutil.NewWorkspace", func(tb testing.TB, tx pgx.Tx) { NewWorkspace(tb, tx, -1) }},
		{"testutil.AddMember", func(tb testing.TB, tx pgx.Tx) {
			u := NewUser(tb, tx)
			AddMember(tb, tx, NewWorkspace(tb, tx, u.ID).ID, NewUser(tb, tx).ID, "admin")
		}},
		{"testutil.NewWorkbench", func(tb testing.TB, tx pgx.Tx) { NewWorkbench(tb, tx, -1) }},
		{"testutil.NewResource", func(tb testing.TB, tx pgx.Tx) {
			NewResource(tb, tx, NewWorkspace(tb, tx, NewUser(tb, tx).ID).ID, "lost")
		}},
		{"testutil.NewQuestion", func(tb testing.TB, tx pgx.Tx) {
			NewQuestion(tb, tx, NewWorkbench(tb, tx, NewWorkspace(tb, tx, NewUser(tb, tx).ID).ID).ID, "essay")
		}},
		{"testutil.NewQuiz", func(tb testing.TB, tx pgx.Tx) { NewQuiz(tb, tx, -1, nil) }},
		{"testutil.NewQuiz", func(tb testing.TB, tx pgx.Tx) { // a question that does not exist
			NewQuiz(tb, tx, NewWorkspace(tb, tx, NewUser(tb, tx).ID).ID, []int64{-1})
		}},
		{"testutil.NewAttempt", func(tb testing.TB, tx pgx.Tx) { NewAttempt(tb, tx, -1, NewUser(tb, tx).ID) }},
		{"testutil.NewFlashcardSet", func(tb testing.TB, tx pgx.Tx) { NewFlashcardSet(tb, tx, -1) }},
		{"testutil.NewFlashcard", func(tb testing.TB, tx pgx.Tx) { NewFlashcard(tb, tx, -1) }},
		{"testutil.NewChat", func(tb testing.TB, tx pgx.Tx) { NewChat(tb, tx, -1, NewUser(tb, tx).ID) }},
		{"testutil.NewMessage", func(tb testing.TB, tx pgx.Tx) { NewMessage(tb, tx, -1) }},
		{"testutil.NewMessage", func(tb testing.TB, tx pgx.Tx) { // a role the table does not take
			u := NewUser(tb, tx)
			chat := NewChat(tb, tx, NewWorkbench(tb, tx, NewWorkspace(tb, tx, u.ID).ID).ID, u.ID)
			NewMessage(tb, tx, chat.ID, func(m *db.Message) { m.Role = "system" })
		}},
		{"testutil.NewAttemptAnswer", func(tb testing.TB, tx pgx.Tx) { NewAttemptAnswer(tb, tx, -1, -1) }}, // no such question
		{"testutil.NewAttemptAnswer", func(tb testing.TB, tx pgx.Tx) { // no such attempt
			u := NewUser(tb, tx)
			NewAttemptAnswer(tb, tx, -1, NewQuestion(tb, tx, NewWorkbench(tb, tx, NewWorkspace(tb, tx, u.ID).ID).ID, "true_false").ID)
		}},
	} {
		t.Run(tt.factory, func(t *testing.T) {
			tx := Tx(t)
			f := try(t, func(tb testing.TB) { tt.make(tb, tx) })
			if !f.failed || !strings.HasPrefix(f.message, tt.factory+": ") {
				t.Errorf("failed %v with %q; want a failure of %s", f.failed, f.message, tt.factory)
			}
		})
	}
}

// A set and its cards, as the app reads them: each card at the end of the
// set when it is made, from position 0, with a front of its own; a change
// function may put one elsewhere.
func TestFlashcardFactories(t *testing.T) {
	tx := Tx(t)
	q := db.New(tx)
	ws := NewWorkspace(t, tx, NewUser(t, tx).ID)
	set := NewFlashcardSet(t, tx, ws.ID)
	if set.Title != "Cell parts" || set.Description != "" || set.CreatedByID != nil || set.WorkspaceID != ws.ID ||
		set.CreatedAt.IsZero() || set.UpdatedAt.IsZero() {
		t.Errorf("the set: %+v", set)
	}
	first, second := NewFlashcard(t, tx, set.ID), NewFlashcard(t, tx, set.ID)
	moved := NewFlashcard(t, tx, set.ID, func(c *db.Flashcard) { c.Position, c.Front, c.Back = 0, "Mitosis", "Cell division into two." })
	if first.Position != 0 || second.Position != 1 || first.Front == second.Front || first.Back == "" || moved.Front != "Mitosis" {
		t.Errorf("the cards: %+v, %+v, %+v", first, second, moved)
	}
	cards, err := q.ListFlashcards(context.Background(), set.ID)
	if err != nil || len(cards) != 3 || cards[0].ID != first.ID || cards[1].ID != moved.ID || cards[2].ID != second.ID {
		t.Errorf("ListFlashcards: %+v, %v; want the first, the moved one (both at 0), then the second", cards, err)
	}
}

// A chat and its messages, as the app reads them: "New chat" with the
// user's question by default; a change function sets any column.
func TestChatFactories(t *testing.T) {
	tx := Tx(t)
	ctx := context.Background()
	u := NewUser(t, tx)
	wb := NewWorkbench(t, tx, NewWorkspace(t, tx, u.ID).ID)
	chat := NewChat(t, tx, wb.ID, u.ID)
	if chat.Title != "New chat" || chat.WorkbenchID != wb.ID || chat.UserID != u.ID || chat.CreatedAt.IsZero() || !chat.UpdatedAt.Equal(chat.CreatedAt) {
		t.Errorf("the chat: %+v", chat)
	}
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	named := NewChat(t, tx, wb.ID, u.ID, func(c *db.Chat) { c.Title, c.UpdatedAt = "Hüceyrə", hourAgo })
	if named.Title != "Hüceyrə" || !named.UpdatedAt.Equal(hourAgo) {
		t.Errorf("the changed chat: %+v", named)
	}
	question := NewMessage(t, tx, chat.ID)
	answer := NewMessage(t, tx, chat.ID, func(m *db.Message) { m.Role, m.Content, m.CreatedAt = "assistant", "The unit of life.", hourAgo })
	if question.Role != "user" || question.Content != "What is a cell?" || question.ChatID != chat.ID || question.CreatedAt.IsZero() ||
		question.Status != "complete" || question.ErrorCode != nil {
		t.Errorf("the question: %+v", question)
	}
	code := "rate_limited"
	failed := NewMessage(t, tx, chat.ID, func(m *db.Message) { m.Role, m.Status, m.ErrorCode = "assistant", "failed", &code })
	if failed.Status != "failed" || failed.ErrorCode == nil || *failed.ErrorCode != "rate_limited" {
		t.Errorf("the failed answer: %+v", failed)
	}
	if answer.Role != "assistant" || answer.Content != "The unit of life." || !answer.CreatedAt.Equal(hourAgo) || answer.ID <= question.ID {
		t.Errorf("the answer: %+v", answer)
	}
	rows, err := db.New(tx).ListChats(ctx, db.ListChatsParams{WorkbenchID: wb.ID, UserID: u.ID})
	if err != nil || len(rows) != 2 || rows[0].ID != chat.ID || rows[0].MessageCount != 3 || rows[1].ID != named.ID {
		t.Errorf("ListChats: %+v, %v; want the chat with 3 messages, then the one updated an hour ago", rows, err)
	}
}
