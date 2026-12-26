-- name: ListWorkbenchFilesForAI :many
-- ListWorkbenchFilesForAI lists the resources linked to the workbench with
-- what question generation needs of each: its extraction status, its file
-- and its Gemini copy. It returns the columns of GetResourceForProcessing,
-- so each row converts to a resource.Resource for EnsureGeminiFile. Never
-- send its rows to the client: file_path and the Gemini copy are internal.
-- It checks no membership: use GetWorkbenchForUser first.
SELECT r.id, r.workspace_id, r.file_path, r.mime_type, r.size_bytes, r.extraction_status,
       r.gemini_file_name, r.gemini_file_uri, r.gemini_expires_at
FROM workbench_resources wr
JOIN resources r ON r.id = wr.resource_id
WHERE wr.workbench_id = sqlc.arg(workbench_id)
ORDER BY r.id;

-- name: CreateQuestion :one
-- CreateQuestion inserts one question of the workbench. options is a JSON
-- list of strings. It checks no permission: call it after LockWorkbench, in
-- the same transaction.
INSERT INTO questions (workbench_id, type, difficulty, text, options, correct_answer, explanation)
VALUES (sqlc.arg(workbench_id), sqlc.arg('type'), sqlc.arg(difficulty), sqlc.arg('text'), sqlc.arg(options),
        sqlc.arg(correct_answer), sqlc.arg(explanation))
RETURNING *;

-- name: ListQuestions :many
-- ListQuestions returns the questions of the workbench, oldest first: in the
-- order they were made. It checks no membership: use GetWorkbenchForUser
-- first.
SELECT * FROM questions
WHERE workbench_id = sqlc.arg(workbench_id)
ORDER BY id;

-- name: ListQuestionTexts :many
-- ListQuestionTexts returns the texts of the workbench's questions, newest
-- first: a generation lists the newest in its prompt, so the AI does not
-- write them again, and drops every new question that repeats one. It
-- checks no membership: use GetWorkbenchForUser first.
SELECT text FROM questions
WHERE workbench_id = sqlc.arg(workbench_id)
ORDER BY id DESC;

-- name: GetQuestionForUser :one
-- GetQuestionForUser finds the question together with its workspace and the
-- user's role in it, in one query: the child-row pattern (see
-- workspace.CheckRole), through the question's workbench. pgx.ErrNoRows
-- means there is no such question, or the user is not in its workspace: the
-- two must look the same.
SELECT q.*, w.workspace_id, m.role
FROM questions q
JOIN workbenches w ON w.id = q.workbench_id
JOIN workspace_members m ON m.workspace_id = w.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE q.id = sqlc.arg(id);

-- name: UpdateQuestion :one
-- UpdateQuestion writes every field of the question, only when the user may
-- edit its workspace (owner or editor: keep this in step with Role.Can), so
-- a bug in Go cannot change it. pgx.ErrNoRows means there is no such
-- question, or the user may not change it.
UPDATE questions
SET type = sqlc.arg('type'), difficulty = sqlc.arg(difficulty), text = sqlc.arg('text'),
    options = sqlc.arg(options), correct_answer = sqlc.arg(correct_answer), explanation = sqlc.arg(explanation)
WHERE questions.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workbenches w
      JOIN workspace_members m ON m.workspace_id = w.workspace_id
      WHERE w.id = questions.workbench_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING *;

-- name: DeleteQuestion :execrows
-- DeleteQuestion deletes the question, and with it (ON DELETE CASCADE) its
-- place in quizzes, only when the user may edit its workspace (owner or
-- editor: keep this in step with Role.Can), so a bug in Go cannot delete it.
-- The answers to it in past quiz attempts stay, with their copy of the
-- question (their question_id becomes NULL). 0 rows means there is no such
-- question, or the user may not delete it.
DELETE FROM questions
WHERE questions.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workbenches w
      JOIN workspace_members m ON m.workspace_id = w.workspace_id
      WHERE w.id = questions.workbench_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );

-- name: ReplaceQuestion :one
-- ReplaceQuestion writes the new question of a regeneration over the old
-- one, in place: the same id, so the quizzes that use the question keep it.
-- It writes only while the question is still the one the regeneration read
-- (the same updated_at: an edit made meanwhile wins), and only when the user
-- may edit its workspace (owner or editor: keep this in step with Role.Can).
-- pgx.ErrNoRows means the question was changed or deleted meanwhile, or the
-- user may not change it.
UPDATE questions
SET type = sqlc.arg('type'), difficulty = sqlc.arg(difficulty), text = sqlc.arg('text'),
    options = sqlc.arg(options), correct_answer = sqlc.arg(correct_answer), explanation = sqlc.arg(explanation)
WHERE questions.id = sqlc.arg(id) AND questions.updated_at = sqlc.arg(updated_at)
  AND EXISTS (
      SELECT 1 FROM workbenches w
      JOIN workspace_members m ON m.workspace_id = w.workspace_id
      WHERE w.id = questions.workbench_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING *;

-- name: GetWorkbenchForExport :one
-- GetWorkbenchForExport finds the workbench with the name of its workspace
-- and the user's role in it, in one query: the child-row pattern (see
-- workspace.CheckRole). pgx.ErrNoRows means there is no such workbench, or
-- the user is not in its workspace: the two must look the same.
SELECT w.id, w.name, ws.name AS workspace_name, m.role
FROM workbenches w
JOIN workspaces ws ON ws.id = w.workspace_id
JOIN workspace_members m ON m.workspace_id = w.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE w.id = sqlc.arg(id);

-- name: ListQuestionsForExport :many
-- ListQuestionsForExport returns the first questions of the workbench,
-- oldest first, at most limit of them, each with total: how many questions
-- the workbench has in all. count(*) OVER () counts the rows before LIMIT
-- cuts them. It checks no membership: use GetWorkbenchForExport first.
SELECT q.*, count(*) OVER () AS total
FROM questions q
WHERE q.workbench_id = sqlc.arg(workbench_id)
ORDER BY q.id
LIMIT sqlc.arg('limit');
