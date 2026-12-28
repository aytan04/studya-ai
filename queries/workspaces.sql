-- name: GetMembership :one
-- GetMembership returns the user's role in the workspace. pgx.ErrNoRows means
-- they are not a member, or there is no such workspace. workspace.Access calls
-- it before anything touches the workspace.
SELECT role FROM workspace_members
WHERE workspace_id = sqlc.arg(workspace_id) AND user_id = sqlc.arg(user_id);

-- name: CreateWorkspace :one
-- CreateWorkspace does not make the owner a member: call AddMember with role
-- 'owner' in the same transaction (database.WithTx).
INSERT INTO workspaces (name, owner_id)
VALUES (sqlc.arg(name), sqlc.arg(owner_id))
RETURNING *;

-- name: AddMember :one
-- AddMember checks no permission in SQL, unlike the queries that change a
-- workspace: the first member is the owner, added as the workspace is created,
-- before anyone is a member. Its caller checks.
INSERT INTO workspace_members (workspace_id, user_id, role)
VALUES (sqlc.arg(workspace_id), sqlc.arg(user_id), sqlc.arg(role))
RETURNING *;

-- name: ListWorkspacesForUser :many
-- ListWorkspacesForUser returns the workspaces the user is a member of, with
-- their role in each, most recently updated first.
SELECT w.id, w.name, w.owner_id, w.created_at, w.updated_at, m.role,
       (SELECT count(*) FROM workspace_members c WHERE c.workspace_id = w.id) AS member_count
FROM workspaces w
JOIN workspace_members m ON m.workspace_id = w.id
WHERE m.user_id = sqlc.arg(user_id)
ORDER BY w.updated_at DESC, w.id DESC;

-- name: GetWorkspaceForUser :one
-- GetWorkspaceForUser returns what ListWorkspacesForUser does, for one
-- workspace. pgx.ErrNoRows means the user is not a member, or there is no such
-- workspace.
SELECT w.id, w.name, w.owner_id, w.created_at, w.updated_at, m.role,
       (SELECT count(*) FROM workspace_members c WHERE c.workspace_id = w.id) AS member_count
FROM workspaces w
JOIN workspace_members m ON m.workspace_id = w.id
WHERE w.id = sqlc.arg(id) AND m.user_id = sqlc.arg(user_id);

-- name: UpdateWorkspaceName :one
-- UpdateWorkspaceName renames the workspace only when the user is in it as a
-- role that may edit it (owner or editor: keep this in step with Role.Can), so
-- a bug in Go cannot rename someone else's workspace. pgx.ErrNoRows means
-- there is no such workspace, or the user may not rename it.
UPDATE workspaces SET name = sqlc.arg(name)
WHERE workspaces.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = workspaces.id
        AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING *;

-- name: DeleteWorkspaceByOwner :execrows
-- DeleteWorkspaceByOwner deletes the workspace, and with it everything in it
-- (ON DELETE CASCADE), only when owner_id owns it, so a bug in Go cannot
-- delete someone else's workspace. 0 rows means there is no such workspace,
-- or the user does not own it.
DELETE FROM workspaces
WHERE id = sqlc.arg(id) AND owner_id = sqlc.arg(owner_id);

-- name: LockWorkspaceForDelete :one
-- LockWorkspaceForDelete locks the workspace's row until the transaction ends,
-- only when owner_id owns it. An upload that is inserting its row holds a lock
-- on the workspace too (LockWorkspaceForUpload, and the foreign key): this
-- waits until that upload commits, so ListWorkspaceFileKeys after it sees the
-- upload's file, and an upload that comes later finds no workspace. Call it in
-- a transaction. pgx.ErrNoRows means there is no such workspace, or the user
-- does not own it.
SELECT id FROM workspaces
WHERE id = sqlc.arg(id) AND owner_id = sqlc.arg(owner_id)
FOR UPDATE;

-- name: ListWorkspaceFileKeys :many
-- ListWorkspaceFileKeys returns the storage key (file_path) and the Gemini
-- copy (NULL: none) of every file of the workspace, for deleting them once
-- their rows are gone. It checks no permission: call it after
-- LockWorkspaceForDelete, in the same transaction.
SELECT file_path, gemini_file_name, gemini_expires_at FROM resources
WHERE workspace_id = sqlc.arg(workspace_id)
ORDER BY id;

-- name: GetWorkspaceCounts :one
-- GetWorkspaceCounts counts what the workspace holds, in one query. Questions
-- and chats belong to a workbench, so they are counted through workbenches.
-- chats counts only the user's own chats: a chat is private, so even the
-- number of the others' is theirs. It checks no membership: call
-- workspace.Access.Require first.
SELECT
    (SELECT count(*) FROM workspace_members m WHERE m.workspace_id = sqlc.arg(workspace_id)) AS members,
    (SELECT count(*) FROM workbenches wb WHERE wb.workspace_id = sqlc.arg(workspace_id)) AS workbenches,
    (SELECT count(*) FROM resources r WHERE r.workspace_id = sqlc.arg(workspace_id)) AS resources,
    (SELECT count(*) FROM questions q
        JOIN workbenches wb ON wb.id = q.workbench_id
        WHERE wb.workspace_id = sqlc.arg(workspace_id)) AS questions,
    (SELECT count(*) FROM quizzes qz WHERE qz.workspace_id = sqlc.arg(workspace_id)) AS quizzes,
    (SELECT count(*) FROM flashcard_sets fs WHERE fs.workspace_id = sqlc.arg(workspace_id)) AS flashcard_sets,
    (SELECT count(*) FROM chats c
        JOIN workbenches wb ON wb.id = c.workbench_id
        WHERE wb.workspace_id = sqlc.arg(workspace_id) AND c.user_id = sqlc.arg(user_id)) AS chats;

-- name: ListRecentActivity :many
-- ListRecentActivity returns the newest workbenches, resources, quizzes and
-- flashcard sets of the workspace as one list, newest first. type says which
-- of the four a row is, title is its name. Rows created at the same moment
-- (in one transaction) come newest id first. It checks no membership: call
-- workspace.Access.Require first.
SELECT 'workbench' AS type, wb.id, wb.name AS title, wb.created_at
FROM workbenches wb WHERE wb.workspace_id = sqlc.arg(workspace_id)
UNION ALL
SELECT 'resource', r.id, r.original_name, r.created_at
FROM resources r WHERE r.workspace_id = sqlc.arg(workspace_id)
UNION ALL
SELECT 'quiz', qz.id, qz.title, qz.created_at
FROM quizzes qz WHERE qz.workspace_id = sqlc.arg(workspace_id)
UNION ALL
SELECT 'flashcard_set', fs.id, fs.title, fs.created_at
FROM flashcard_sets fs WHERE fs.workspace_id = sqlc.arg(workspace_id)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('limit');
