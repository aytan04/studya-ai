package testutil

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/storage"
)

// The factories below insert one row each, and return it as the database
// has it. conn is a Tx or the pool (DB). A factory takes the ids of the rows
// the new one belongs to, as tests and API answers have them. Each change
// function, if given, may change the row before the insert: any column but
// the id. A time left zero becomes now(). For example:
//
//	ana := testutil.NewUser(t, tx, func(u *db.User) { u.Name = "Ana" })
//	ws := testutil.NewWorkspace(t, tx, ana.ID)
//	testutil.AddMember(t, tx, ws.ID, bob.ID, "editor")
//
// A factory fails the test when the database refuses the row: a role or a
// status that it does not know, or the id of a row that does not exist.

// Email returns a new email address that no real account has: example.com
// is kept for examples. The SQL in README.md that deletes the users a
// killed test left behind looks for its start, "integration-".
func Email() string {
	return "integration-" + strings.ToLower(rand.Text()) + "@example.com"
}

// NewUser inserts a user with a new Email, the name "Test user" and no
// password (WithPassword gives one). The user is deleted when the test
// ends, and with them every workspace they own, and all in it. For a user
// made in a Tx, the pool cannot see the row, so that delete finds nothing,
// and the rollback removes the row.
func NewUser(t testing.TB, conn db.DBTX, change ...func(*db.User)) db.User {
	t.Helper()
	u := db.User{Email: Email(), Name: "Test user"}
	for _, c := range change {
		c(&u)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO users (email, password_hash, name, google_id, refresh_token_hash, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()), COALESCE($7, now()))
		RETURNING id, email, password_hash, name, google_id, refresh_token_hash, created_at, updated_at`,
		u.Email, u.PasswordHash, u.Name, u.GoogleID, u.RefreshTokenHash, nullIfZero(u.CreatedAt), nullIfZero(u.UpdatedAt),
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Name, &u.GoogleID, &u.RefreshTokenHash, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewUser: %v", err)
	}
	deleteUsersAtEnd(t, "id = $1", u.ID)
	return u
}

// weakParams make an argon2id hash in a moment; the app's own params take a
// noticeable time. The app reads the params from the hash that it checks,
// so a password hashed with these signs in all the same.
var weakParams = &argon2id.Params{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}

// WithPassword gives NewUser's user the password, so that they can sign in
// with POST /auth/login.
func WithPassword(password string) func(*db.User) {
	return func(u *db.User) {
		hash, err := argon2id.CreateHash(password, weakParams)
		if err != nil {
			panic(err) // only crypto/rand can fail here, and since Go 1.24 it crashes instead
		}
		u.PasswordHash = &hash
	}
}

// DeleteUserAtEnd deletes the user with this email when the test ends, as
// NewUser does for its own users: it is for a user that a request made on
// the pool (POST /auth/register, a first Google sign-in).
func DeleteUserAtEnd(t testing.TB, email string) {
	t.Helper()
	deleteUsersAtEnd(t, "lower(email) = lower($1)", email)
}

// deleteUsersAtEnd deletes the users that match where, on the pool, when
// the test ends. A delete that fails, or that waits more than 10 seconds
// (for a lock that the test itself still holds), fails the test: it would
// leave rows behind.
func deleteUsersAtEnd(t testing.TB, where string, arg any) {
	t.Helper()
	pool := DB(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE "+where, arg); err != nil {
			t.Errorf("testutil: delete the user (%s, %v) at the end of the test: %v", where, arg, err)
		}
	})
}

// NewWorkspace inserts a workspace named "Biology", owned by ownerID, and
// makes the owner its first member, with the role "owner", as the app does.
func NewWorkspace(t testing.TB, conn db.DBTX, ownerID int64, change ...func(*db.Workspace)) db.Workspace {
	t.Helper()
	ws := db.Workspace{Name: "Biology", OwnerID: ownerID}
	for _, c := range change {
		c(&ws)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO workspaces (name, owner_id, created_at, updated_at)
		VALUES ($1, $2, COALESCE($3, now()), COALESCE($4, now()))
		RETURNING id, name, owner_id, created_at, updated_at`,
		ws.Name, ws.OwnerID, nullIfZero(ws.CreatedAt), nullIfZero(ws.UpdatedAt),
	).Scan(&ws.ID, &ws.Name, &ws.OwnerID, &ws.CreatedAt, &ws.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewWorkspace: %v", err)
	}
	AddMember(t, conn, ws.ID, ws.OwnerID, "owner")
	return ws
}

// AddMember makes the user a member of the workspace with the role:
// "owner", "editor" or "member".
func AddMember(t testing.TB, conn db.DBTX, workspaceID, userID int64, role string) db.WorkspaceMember {
	t.Helper()
	m, err := db.New(conn).AddMember(context.Background(), db.AddMemberParams{WorkspaceID: workspaceID, UserID: userID, Role: role})
	if err != nil {
		t.Fatalf("testutil.AddMember: %v", err)
	}
	return m
}

// NewWorkbench inserts a workbench named "Cells" in the workspace. It has no
// creator (created_by_id is NULL, as after its creator deleted their
// account): a change function can set one.
func NewWorkbench(t testing.TB, conn db.DBTX, workspaceID int64, change ...func(*db.Workbench)) db.Workbench {
	t.Helper()
	wb := db.Workbench{WorkspaceID: workspaceID, Name: "Cells"}
	for _, c := range change {
		c(&wb)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO workbenches (workspace_id, name, created_by_id, created_at, updated_at)
		VALUES ($1, $2, $3, COALESCE($4, now()), COALESCE($5, now()))
		RETURNING id, workspace_id, name, created_by_id, created_at, updated_at`,
		wb.WorkspaceID, wb.Name, wb.CreatedByID, nullIfZero(wb.CreatedAt), nullIfZero(wb.UpdatedAt),
	).Scan(&wb.ID, &wb.WorkspaceID, &wb.Name, &wb.CreatedByID, &wb.CreatedAt, &wb.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewWorkbench: %v", err)
	}
	return wb
}

// NewResource inserts the row of an uploaded file in the workspace, with
// the extraction status: "pending", "processing", "done", "failed" or
// "skipped". It is a PDF named "cells.pdf" of 2048 bytes, with no uploader,
// no text and no Gemini copy; a "processing" one has processing_started_at
// now, as a worker's claim sets it. Its file_path is a new storage key, but
// no file is saved there: a test that needs the file uploads it through the
// route instead.
func NewResource(t testing.TB, conn db.DBTX, workspaceID int64, status string, change ...func(*db.Resource)) db.Resource {
	t.Helper()
	r := db.Resource{
		WorkspaceID:      workspaceID,
		OriginalName:     "cells.pdf",
		FilePath:         storage.NewKey(workspaceID, ".pdf"),
		MimeType:         "application/pdf",
		SizeBytes:        2048,
		ExtractionStatus: status,
	}
	if status == "processing" {
		now := time.Now()
		r.ProcessingStartedAt = &now
	}
	for _, c := range change {
		c(&r)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO resources (workspace_id, uploaded_by_id, original_name, file_path, mime_type, size_bytes,
			gemini_file_name, gemini_file_uri, gemini_expires_at, content_html, extraction_status, created_at,
			extraction_error, processing_started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, COALESCE($12, now()), $13, $14)
		RETURNING id, workspace_id, uploaded_by_id, original_name, file_path, mime_type, size_bytes,
			gemini_file_name, gemini_file_uri, gemini_expires_at, content_html, extraction_status, created_at,
			extraction_error, processing_started_at`,
		r.WorkspaceID, r.UploadedByID, r.OriginalName, r.FilePath, r.MimeType, r.SizeBytes,
		r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt, r.ContentHtml, r.ExtractionStatus, nullIfZero(r.CreatedAt),
		r.ExtractionError, r.ProcessingStartedAt,
	).Scan(&r.ID, &r.WorkspaceID, &r.UploadedByID, &r.OriginalName, &r.FilePath, &r.MimeType, &r.SizeBytes,
		&r.GeminiFileName, &r.GeminiFileUri, &r.GeminiExpiresAt, &r.ContentHtml, &r.ExtractionStatus, &r.CreatedAt,
		&r.ExtractionError, &r.ProcessingStartedAt)
	if err != nil {
		t.Fatalf("testutil.NewResource: %v", err)
	}
	return r
}

// NewQuestion inserts a question of the workbench, of the type:
// "multiple_choice", "true_false" or "short_answer". It has medium
// difficulty, and the options and the correct answer that the app stores
// for that type. Its text is new each time, so no two questions repeat each
// other.
func NewQuestion(t testing.TB, conn db.DBTX, workbenchID int64, typ string, change ...func(*db.Question)) db.Question {
	t.Helper()
	q := db.Question{
		WorkbenchID: workbenchID,
		Type:        typ,
		Difficulty:  "medium",
		Text:        "What does question " + strings.ToLower(rand.Text()[:8]) + " ask?",
		Options:     json.RawMessage(`[]`),
		Explanation: "Page 1.",
	}
	switch typ {
	case "multiple_choice":
		q.Options, q.CorrectAnswer = json.RawMessage(`["Mitosis","Meiosis","Osmosis","Fission"]`), "Mitosis"
	case "true_false":
		q.Options, q.CorrectAnswer = json.RawMessage(`["True","False"]`), "True"
	default:
		q.CorrectAnswer = "By mitosis"
	}
	for _, c := range change {
		c(&q)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO questions (workbench_id, type, difficulty, text, options, correct_answer, explanation, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE($8, now()), COALESCE($9, now()))
		RETURNING id, workbench_id, type, difficulty, text, options, correct_answer, explanation, created_at, updated_at`,
		q.WorkbenchID, q.Type, q.Difficulty, q.Text, q.Options, q.CorrectAnswer, q.Explanation,
		nullIfZero(q.CreatedAt), nullIfZero(q.UpdatedAt),
	).Scan(&q.ID, &q.WorkbenchID, &q.Type, &q.Difficulty, &q.Text, &q.Options, &q.CorrectAnswer, &q.Explanation,
		&q.CreatedAt, &q.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewQuestion: %v", err)
	}
	return q
}

// NewQuiz inserts a quiz titled "Week 1 quiz" in the workspace, with no
// creator, and puts the questions in it in the order given: the first at
// position 1, as POST /quizzes does. It does not check that the questions
// are the workspace's, so a test can make a row that the app never would.
func NewQuiz(t testing.TB, conn db.DBTX, workspaceID int64, questionIDs []int64, change ...func(*db.Quiz)) db.Quiz {
	t.Helper()
	qz := db.Quiz{WorkspaceID: workspaceID, Title: "Week 1 quiz"}
	for _, c := range change {
		c(&qz)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO quizzes (workspace_id, title, created_by_id, created_at)
		VALUES ($1, $2, $3, COALESCE($4, now()))
		RETURNING id, workspace_id, title, created_by_id, created_at`,
		qz.WorkspaceID, qz.Title, qz.CreatedByID, nullIfZero(qz.CreatedAt),
	).Scan(&qz.ID, &qz.WorkspaceID, &qz.Title, &qz.CreatedByID, &qz.CreatedAt)
	if err != nil {
		t.Fatalf("testutil.NewQuiz: %v", err)
	}
	for i, id := range questionIDs {
		if _, err := conn.Exec(context.Background(),
			"INSERT INTO quiz_questions (quiz_id, question_id, position) VALUES ($1, $2, $3)", qz.ID, id, i+1); err != nil {
			t.Fatalf("testutil.NewQuiz: question %d: %v", id, err)
		}
	}
	return qz
}

// NewAttempt inserts an attempt of the user at the quiz, with no answers:
// a score of 0 out of 0, and a percentage of 0, unless a change function
// sets them.
func NewAttempt(t testing.TB, conn db.DBTX, quizID, userID int64, change ...func(*db.QuizAttempt)) db.QuizAttempt {
	t.Helper()
	a := db.QuizAttempt{QuizID: quizID, UserID: userID}
	for _, c := range change {
		c(&a)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO quiz_attempts (quiz_id, user_id, score, total, percentage, submitted_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()))
		RETURNING id, quiz_id, user_id, score, total, submitted_at, percentage`,
		a.QuizID, a.UserID, a.Score, a.Total, a.Percentage, nullIfZero(a.SubmittedAt),
	).Scan(&a.ID, &a.QuizID, &a.UserID, &a.Score, &a.Total, &a.SubmittedAt, &a.Percentage)
	if err != nil {
		t.Fatalf("testutil.NewAttempt: %v", err)
	}
	return a
}

// NewAttemptAnswer inserts the answer to the question in the attempt, with
// a copy of the question as its row is now, as an attempt saves it. The
// answer is the question's correct answer, answered and right, at position
// 1, unless a change function sets other values; the copy is read before the
// change functions run, so they may change it too. The question must exist.
func NewAttemptAnswer(t testing.TB, conn db.DBTX, attemptID, questionID int64, change ...func(*db.AttemptAnswer)) db.AttemptAnswer {
	t.Helper()
	ctx := context.Background()
	a := db.AttemptAnswer{AttemptID: attemptID, QuestionID: &questionID, Position: 1, IsCorrect: true, Answered: true}
	err := conn.QueryRow(ctx, "SELECT type, text, options, correct_answer, explanation FROM questions WHERE id = $1", questionID).
		Scan(&a.QuestionType, &a.QuestionText, &a.QuestionOptions, &a.CorrectAnswer, &a.Explanation)
	if err != nil {
		t.Fatalf("testutil.NewAttemptAnswer: read question %d: %v", questionID, err)
	}
	a.Answer = a.CorrectAnswer
	for _, c := range change {
		c(&a)
	}
	err = conn.QueryRow(ctx, `
		INSERT INTO attempt_answers (attempt_id, question_id, answer, is_correct, position, question_type,
			question_text, question_options, correct_answer, explanation, answered)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id`,
		a.AttemptID, a.QuestionID, a.Answer, a.IsCorrect, a.Position, a.QuestionType,
		a.QuestionText, a.QuestionOptions, a.CorrectAnswer, a.Explanation, a.Answered,
	).Scan(&a.ID)
	if err != nil {
		t.Fatalf("testutil.NewAttemptAnswer: %v", err)
	}
	return a
}

// NewFlashcardSet inserts a flashcard set titled "Cell parts" in the
// workspace, with no description and no creator.
func NewFlashcardSet(t testing.TB, conn db.DBTX, workspaceID int64, change ...func(*db.FlashcardSet)) db.FlashcardSet {
	t.Helper()
	s := db.FlashcardSet{WorkspaceID: workspaceID, Title: "Cell parts"}
	for _, c := range change {
		c(&s)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO flashcard_sets (workspace_id, title, description, created_by_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, now()), COALESCE($6, now()))
		RETURNING id, workspace_id, title, description, created_by_id, created_at, updated_at`,
		s.WorkspaceID, s.Title, s.Description, s.CreatedByID, nullIfZero(s.CreatedAt), nullIfZero(s.UpdatedAt),
	).Scan(&s.ID, &s.WorkspaceID, &s.Title, &s.Description, &s.CreatedByID, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewFlashcardSet: %v", err)
	}
	return s
}

// NewFlashcard inserts a card at the end of the set: at its highest
// position + 1, or at 0 in an empty set, as POST /flashcards/sets/:id/cards
// puts it. Its front is new each time, so no two cards repeat each other.
func NewFlashcard(t testing.TB, conn db.DBTX, setID int64, change ...func(*db.Flashcard)) db.Flashcard {
	t.Helper()
	ctx := context.Background()
	c := db.Flashcard{SetID: setID, Front: "What does card " + strings.ToLower(rand.Text()[:8]) + " ask?", Back: "What it says."}
	if err := conn.QueryRow(ctx, "SELECT COALESCE(max(position) + 1, 0) FROM flashcards WHERE set_id = $1", setID).Scan(&c.Position); err != nil {
		t.Fatalf("testutil.NewFlashcard: the next position: %v", err)
	}
	for _, ch := range change {
		ch(&c)
	}
	err := conn.QueryRow(ctx, `
		INSERT INTO flashcards (set_id, front, back, position, created_at, updated_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, now()), COALESCE($6, now()))
		RETURNING id, set_id, front, back, position, created_at, updated_at`,
		c.SetID, c.Front, c.Back, c.Position, nullIfZero(c.CreatedAt), nullIfZero(c.UpdatedAt),
	).Scan(&c.ID, &c.SetID, &c.Front, &c.Back, &c.Position, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewFlashcard: %v", err)
	}
	return c
}

// NewChat inserts a chat titled "New chat" of the user in the workbench,
// with no messages. The database does not check that the user is in the
// workbench's workspace: the app does.
func NewChat(t testing.TB, conn db.DBTX, workbenchID, userID int64, change ...func(*db.Chat)) db.Chat {
	t.Helper()
	c := db.Chat{WorkbenchID: workbenchID, UserID: userID, Title: "New chat"}
	for _, ch := range change {
		ch(&c)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO chats (workbench_id, user_id, title, created_at, updated_at)
		VALUES ($1, $2, $3, COALESCE($4, now()), COALESCE($5, now()))
		RETURNING id, workbench_id, user_id, title, created_at, updated_at`,
		c.WorkbenchID, c.UserID, c.Title, nullIfZero(c.CreatedAt), nullIfZero(c.UpdatedAt),
	).Scan(&c.ID, &c.WorkbenchID, &c.UserID, &c.Title, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		t.Fatalf("testutil.NewChat: %v", err)
	}
	return c
}

// NewMessage inserts a message of the chat: the user's question "What is a
// cell?", "complete", unless a change gives it another Role ("assistant",
// for the AI's answer), Content, Status ("streaming", "failed", …),
// ErrorCode or CreatedAt.
func NewMessage(t testing.TB, conn db.DBTX, chatID int64, change ...func(*db.Message)) db.Message {
	t.Helper()
	m := db.Message{ChatID: chatID, Role: "user", Content: "What is a cell?", Status: "complete"}
	for _, ch := range change {
		ch(&m)
	}
	err := conn.QueryRow(context.Background(), `
		INSERT INTO messages (chat_id, role, content, status, error_code, created_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()))
		RETURNING id, chat_id, role, content, created_at, status, error_code`,
		m.ChatID, m.Role, m.Content, m.Status, m.ErrorCode, nullIfZero(m.CreatedAt),
	).Scan(&m.ID, &m.ChatID, &m.Role, &m.Content, &m.CreatedAt, &m.Status, &m.ErrorCode)
	if err != nil {
		t.Fatalf("testutil.NewMessage: %v", err)
	}
	return m
}

// nullIfZero is nil for the zero time, so that the INSERT's COALESCE puts
// now() in its place.
func nullIfZero(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}
