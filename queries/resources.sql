-- name: CountResources :one
-- CountResources counts the files of the workspace, for the limit on uploads.
-- It checks no membership: call workspace.Access.Require first.
SELECT count(*) FROM resources WHERE workspace_id = sqlc.arg(workspace_id);

-- name: LockWorkspaceForUpload :one
-- LockWorkspaceForUpload locks the workspace's row until the transaction ends,
-- so two uploads to it count its files and insert their rows one after the
-- other, and the limit holds. FOR NO KEY UPDATE does not block the inserts of
-- other tables that point to the workspace, but a workspace delete waits for
-- it. It finds the row only when the user may upload (owner or editor: keep
-- this in step with Role.Can). Call it in a transaction. pgx.ErrNoRows means
-- there is no such workspace, or the user may not upload to it.
SELECT w.id FROM workspaces w
WHERE w.id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = w.id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
FOR NO KEY UPDATE OF w;

-- name: CreateResource :one
-- CreateResource inserts the row of an uploaded file. file_path is the storage
-- key (storage.NewKey: "12/<uuid>.pdf"), never a full path on the server. It
-- checks no permission: call it after LockWorkspaceForUpload, in the same
-- transaction. It returns the columns that ListResources does.
INSERT INTO resources (workspace_id, uploaded_by_id, original_name, file_path, mime_type, size_bytes, extraction_status)
VALUES (sqlc.arg(workspace_id), sqlc.arg(uploaded_by_id)::bigint, sqlc.arg(original_name), sqlc.arg(file_path),
        sqlc.arg(mime_type), sqlc.arg(size_bytes), sqlc.arg(extraction_status))
RETURNING id, workspace_id, uploaded_by_id, original_name, mime_type, size_bytes, extraction_status, created_at;

-- name: ListResources :many
-- ListResources returns the files of the workspace, newest first. It selects
-- none of the internal columns (file_path, the Gemini file, the extracted
-- text): server paths and AI file ids must never reach the client. It checks
-- no membership: call workspace.Access.Require first.
SELECT id, workspace_id, uploaded_by_id, original_name, mime_type, size_bytes, extraction_status, created_at
FROM resources
WHERE workspace_id = sqlc.arg(workspace_id)
ORDER BY created_at DESC, id DESC;

-- name: GetResourceForUser :one
-- GetResourceForUser finds the resource's workspace together with the user's
-- role in it, in one query: the child-row pattern (see workspace.CheckRole).
-- pgx.ErrNoRows means there is no such resource, or the user is not in its
-- workspace: the two must look the same.
SELECT r.id, r.workspace_id, m.role FROM resources r
JOIN workspace_members m ON m.workspace_id = r.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE r.id = sqlc.arg(id);

-- name: DeleteResource :one
-- DeleteResource deletes the resource, and with it (ON DELETE CASCADE) its
-- links to workbenches and groups, only when the user may edit its workspace
-- (owner or editor: keep this in step with Role.Can), so a bug in Go cannot
-- delete it. It returns the storage key, for deleting the file next.
-- pgx.ErrNoRows means there is no such resource in that workspace, or the user
-- may not delete it.
DELETE FROM resources
WHERE resources.id = sqlc.arg(id) AND resources.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = resources.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING file_path;
