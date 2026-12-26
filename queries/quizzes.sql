-- name: CreateQuiz :one
-- CreateQuiz inserts the quiz, only when the user may edit the workspace
-- (owner or editor: keep this in step with Role.Can), so a bug in Go cannot
-- make one. FOR KEY SHARE keeps the workspace from being deleted until the
-- transaction ends, but lets other quizzes be made meanwhile. Call it in a
-- transaction, before AddQuizQuestions. pgx.ErrNoRows means there is no such
-- workspace, or the user may not edit it.
INSERT INTO quizzes (workspace_id, title, created_by_id)
SELECT w.id, sqlc.arg(title)::text, sqlc.arg(user_id)::bigint
FROM workspaces w
WHERE w.id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = w.id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
FOR KEY SHARE OF w
RETURNING *;

-- name: AddQuizQuestions :execrows
-- AddQuizQuestions puts the questions with these ids in the quiz, in the
-- order of the list: the first id gets position 1. It takes only questions
-- of the workspace's workbenches: an id that does not exist, or that is
-- another workspace's, adds nothing. So the number of rows tells whether
-- every id was right. FOR KEY SHARE keeps each question from being deleted
-- until the transaction ends; one deleted meanwhile adds nothing. The list
-- must hold each id once (the primary key refuses a repeat).
INSERT INTO quiz_questions (quiz_id, question_id, position)
SELECT sqlc.arg(quiz_id)::bigint, q.id, ids.ord
FROM unnest(sqlc.arg(question_ids)::bigint[]) WITH ORDINALITY AS ids (id, ord)
JOIN questions q ON q.id = ids.id
JOIN workbenches w ON w.id = q.workbench_id
WHERE w.workspace_id = sqlc.arg(workspace_id)
FOR KEY SHARE OF q;

-- name: ListQuizzes :many
-- ListQuizzes returns the quizzes of the workspace, newest first, each with
-- how many questions it has, how many attempts the user made at it, and the
-- best percentage among those. my_best_percentage is 0 when the user made
-- none: my_attempt_count tells the two apart. (sqlc gives no Go type to a
-- max that may be NULL, so the query never returns one.) It checks no
-- membership: call workspace.Access.Require first.
SELECT qz.id, qz.workspace_id, qz.title, qz.created_by_id, qz.created_at,
       (SELECT count(*) FROM quiz_questions qq WHERE qq.quiz_id = qz.id) AS question_count,
       (SELECT count(*) FROM quiz_attempts a WHERE a.quiz_id = qz.id AND a.user_id = sqlc.arg(user_id)) AS my_attempt_count,
       (SELECT coalesce(max(a.percentage), 0) FROM quiz_attempts a
        WHERE a.quiz_id = qz.id AND a.user_id = sqlc.arg(user_id))::integer AS my_best_percentage
FROM quizzes qz
WHERE qz.workspace_id = sqlc.arg(workspace_id)
ORDER BY qz.created_at DESC, qz.id DESC;

-- name: GetQuizForUser :one
-- GetQuizForUser finds the quiz together with the user's role in its
-- workspace, in one query: the child-row pattern (see workspace.CheckRole).
-- pgx.ErrNoRows means there is no such quiz, or the user is not in its
-- workspace: the two must look the same.
SELECT qz.*, m.role FROM quizzes qz
JOIN workspace_members m ON m.workspace_id = qz.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE qz.id = sqlc.arg(id);

-- name: ListQuizQuestions :many
-- ListQuizQuestions returns the questions of the quiz in their order, with
-- their correct answers: the service hides those from a student. It checks
-- no membership: use GetQuizForUser first.
SELECT q.id, qq.position, q.type, q.difficulty, q.text, q.options, q.correct_answer, q.explanation
FROM quiz_questions qq
JOIN questions q ON q.id = qq.question_id
WHERE qq.quiz_id = sqlc.arg(quiz_id)
ORDER BY qq.position, q.id;

-- name: LockQuizForAttempt :one
-- LockQuizForAttempt finds the quiz, only while the user is a member of its
-- workspace (any role may take a quiz): the rule again, in SQL. FOR KEY
-- SHARE keeps the quiz from being deleted until the transaction ends. Call
-- it in a transaction, before LockQuizQuestions. pgx.ErrNoRows means there
-- is no such quiz, or the user is no longer in its workspace.
SELECT qz.id FROM quizzes qz
WHERE qz.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = qz.workspace_id AND m.user_id = sqlc.arg(user_id)
  )
FOR KEY SHARE OF qz;

-- name: LockQuizQuestions :many
-- LockQuizQuestions returns the questions of the quiz in their order, as
-- ListQuizQuestions does, and keeps each from being deleted until the
-- transaction ends (FOR KEY SHARE), so that the answers can point to them.
-- An edit may still change a question meanwhile: the attempt keeps the copy
-- it graded. Call it in a transaction.
SELECT q.id, qq.position, q.type, q.difficulty, q.text, q.options, q.correct_answer, q.explanation
FROM quiz_questions qq
JOIN questions q ON q.id = qq.question_id
WHERE qq.quiz_id = sqlc.arg(quiz_id)
ORDER BY qq.position, q.id
FOR KEY SHARE OF q;

-- name: CreateAttempt :one
-- CreateAttempt inserts the user's attempt at the quiz, with its grade. It
-- checks no membership: call it after LockQuizForAttempt, in the same
-- transaction.
INSERT INTO quiz_attempts (quiz_id, user_id, score, total, percentage)
VALUES (sqlc.arg(quiz_id), sqlc.arg(user_id), sqlc.arg(score), sqlc.arg(total), sqlc.arg(percentage))
RETURNING *;

-- name: CreateAttemptAnswer :one
-- CreateAttemptAnswer inserts one answer of the attempt, with the copy of
-- its question as it was graded. Call it after CreateAttempt, in the same
-- transaction.
INSERT INTO attempt_answers (attempt_id, question_id, answer, is_correct, position,
    question_type, question_text, question_options, correct_answer, explanation, answered)
VALUES (sqlc.arg(attempt_id), sqlc.arg(question_id), sqlc.arg(answer), sqlc.arg(is_correct), sqlc.arg(position),
    sqlc.arg(question_type), sqlc.arg(question_text), sqlc.arg(question_options), sqlc.arg(correct_answer),
    sqlc.arg(explanation), sqlc.arg(answered))
RETURNING *;

-- name: ListAttempts :many
-- ListAttempts returns the attempts at the quiz, newest first, a page at a
-- time, each with the name of the user who made it: only that user's when
-- user_id is set, everyone's when it is NULL. It checks no membership: use
-- GetQuizForUser first.
SELECT a.id, a.user_id, u.name AS user_name, a.score, a.total, a.percentage, a.submitted_at
FROM quiz_attempts a
JOIN users u ON u.id = a.user_id
WHERE a.quiz_id = sqlc.arg(quiz_id)
  AND (sqlc.narg(user_id)::bigint IS NULL OR a.user_id = sqlc.narg(user_id))
ORDER BY a.submitted_at DESC, a.id DESC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: GetAttemptForUser :one
-- GetAttemptForUser finds the quiz with the user's role in its workspace,
-- and the attempt, only when it is an attempt at this quiz, in one query:
-- the child-row pattern (see workspace.CheckRole) for the two rows of the
-- path. pgx.ErrNoRows means there is no such quiz, or the user is not in its
-- workspace. attempt_id NULL means the quiz is there, but the attempt is not
-- one of its attempts. Whose attempt it is (user_id), the service checks.
SELECT m.role, a.id AS attempt_id, a.user_id, a.score, a.total, a.percentage, a.submitted_at
FROM quizzes qz
JOIN workspace_members m ON m.workspace_id = qz.workspace_id AND m.user_id = sqlc.arg(user_id)
LEFT JOIN quiz_attempts a ON a.id = sqlc.arg(attempt_id) AND a.quiz_id = qz.id
WHERE qz.id = sqlc.arg(quiz_id);

-- name: ListAttemptAnswers :many
-- ListAttemptAnswers returns the answers of the attempt in the quiz's order,
-- with their copies of the questions. It never reads the questions table:
-- the copies are what was graded. It checks no membership: use
-- GetAttemptForUser first.
SELECT * FROM attempt_answers
WHERE attempt_id = sqlc.arg(attempt_id)
ORDER BY position, id;

-- name: DeleteQuiz :execrows
-- DeleteQuiz deletes the quiz, and with it (ON DELETE CASCADE) its list of
-- questions and every member's attempts at it, only when the user may edit
-- its workspace (owner or editor: keep this in step with Role.Can), so a bug
-- in Go cannot delete it. The questions themselves stay. 0 rows means there
-- is no such quiz, or the user may not delete it.
DELETE FROM quizzes
WHERE quizzes.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = quizzes.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );
