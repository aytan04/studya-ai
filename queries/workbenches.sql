-- name: CreateWorkbench :one
-- CreateWorkbench checks no permission: call workspace.Access.Require with
-- PermEdit first.
INSERT INTO workbenches (workspace_id, name, created_by_id)
VALUES (sqlc.arg(workspace_id), sqlc.arg(name), sqlc.arg(created_by_id)::bigint)
RETURNING *;

-- name: ListWorkbenches :many
-- ListWorkbenches returns the workbenches of the workspace, each with how many
-- resources are linked to it, most recently updated first. It checks no
-- membership: call workspace.Access.Require first.
SELECT w.*,
       (SELECT count(*) FROM workbench_resources wr WHERE wr.workbench_id = w.id) AS resource_count
FROM workbenches w
WHERE w.workspace_id = sqlc.arg(workspace_id)
ORDER BY w.updated_at DESC, w.id DESC;

-- name: GetWorkbenchForUser :one
-- GetWorkbenchForUser finds the workbench together with the user's role in its
-- workspace, in one query: the child-row pattern (see workspace.CheckRole).
-- pgx.ErrNoRows means there is no such workbench, or the user is not in its
-- workspace: the two must look the same.
SELECT w.*, m.role FROM workbenches w
JOIN workspace_members m ON m.workspace_id = w.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE w.id = sqlc.arg(id);

-- name: RenameWorkbench :one
-- RenameWorkbench renames the workbench only when the user may edit its
-- workspace (owner or editor: keep this in step with Role.Can), so a bug in Go
-- cannot rename it. It returns the workbench with its resource count, as
-- ListWorkbenches does. pgx.ErrNoRows means there is no such workbench in that
-- workspace, or the user may not rename it.
UPDATE workbenches SET name = sqlc.arg(name)
WHERE workbenches.id = sqlc.arg(id) AND workbenches.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = workbenches.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING *, (SELECT count(*) FROM workbench_resources wr WHERE wr.workbench_id = workbenches.id) AS resource_count;

-- name: DeleteWorkbench :execrows
-- DeleteWorkbench deletes the workbench, and with it (ON DELETE CASCADE) its
-- questions, its chats and its links to resources, only when the user may
-- edit its workspace, so a bug in Go cannot delete it. 0 rows means there is
-- no such workbench in that workspace, or the user may not delete it.
DELETE FROM workbenches
WHERE workbenches.id = sqlc.arg(id) AND workbenches.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = workbenches.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );

-- name: ListWorkbenchResources :many
-- ListWorkbenchResources lists the resources linked to the workbench, by name.
-- It selects none of the internal columns (file_path, the Gemini file, the
-- extracted text): server paths and AI file ids must never reach the client.
-- It checks no membership: use GetWorkbenchForUser first.
SELECT r.id, r.original_name, r.mime_type, r.size_bytes, r.extraction_status, r.created_at
FROM workbench_resources wr
JOIN resources r ON r.id = wr.resource_id
WHERE wr.workbench_id = sqlc.arg(workbench_id)
ORDER BY r.original_name, r.id;

-- name: LockWorkbench :one
-- LockWorkbench locks the workbench's row until the transaction ends, so two
-- SetResources on it run one after the other and never mix their lists. Like
-- RenameWorkbench, it finds the row only when the user may edit its
-- workspace. Call it in a transaction. pgx.ErrNoRows means there is no such
-- workbench in that workspace, or the user may not change it.
SELECT w.id FROM workbenches w
WHERE w.id = sqlc.arg(id) AND w.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = w.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
FOR UPDATE OF w;

-- name: ClearWorkbenchResources :exec
-- ClearWorkbenchResources unlinks every resource from the workbench. The
-- resources themselves stay.
DELETE FROM workbench_resources WHERE workbench_id = sqlc.arg(workbench_id);

-- name: LinkWorkbenchResources :execrows
-- LinkWorkbenchResources links the resources with these ids to the workbench,
-- but only those of the workspace: an id that does not exist, or that is
-- another workspace's, links nothing. So the number of rows tells whether
-- every id was right. A resource is linked once, even if its id comes twice.
INSERT INTO workbench_resources (workbench_id, resource_id)
SELECT sqlc.arg(workbench_id)::bigint, r.id FROM resources r
WHERE r.id = ANY(sqlc.arg(resource_ids)::bigint[]) AND r.workspace_id = sqlc.arg(workspace_id);

-- name: TouchWorkbench :exec
-- TouchWorkbench marks the workbench as changed now, so it moves to the top of
-- ListWorkbenches.
UPDATE workbenches SET updated_at = now() WHERE id = sqlc.arg(id);
