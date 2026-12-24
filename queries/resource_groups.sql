-- name: CreateGroup :one
-- CreateGroup makes a group in the workspace; it holds no resources yet. It
-- checks no permission: call workspace.Access.Require with PermEdit first.
INSERT INTO resource_groups (workspace_id, name)
VALUES (sqlc.arg(workspace_id), sqlc.arg(name))
RETURNING *;

-- name: ListGroups :many
-- ListGroups returns the groups of the workspace, oldest first (the order they
-- were made in), each with the ids of its resources, smallest first: an empty
-- array, not NULL, for a group without any. The ::bigint[] makes sqlc give
-- []int64. It checks no membership: call workspace.Access.Require first.
SELECT g.id, g.workspace_id, g.name, g.created_at, g.updated_at,
       COALESCE(array_agg(i.resource_id ORDER BY i.resource_id) FILTER (WHERE i.resource_id IS NOT NULL), '{}')::bigint[] AS resource_ids
FROM resource_groups g
LEFT JOIN resource_group_items i ON i.group_id = g.id
WHERE g.workspace_id = sqlc.arg(workspace_id)
GROUP BY g.id
ORDER BY g.created_at, g.id;

-- name: GetGroup :one
-- GetGroup returns one group as ListGroups does. It checks no membership: call
-- GetGroupForUser first. pgx.ErrNoRows means there is no such group.
SELECT g.id, g.workspace_id, g.name, g.created_at, g.updated_at,
       COALESCE(array_agg(i.resource_id ORDER BY i.resource_id) FILTER (WHERE i.resource_id IS NOT NULL), '{}')::bigint[] AS resource_ids
FROM resource_groups g
LEFT JOIN resource_group_items i ON i.group_id = g.id
WHERE g.id = sqlc.arg(id)
GROUP BY g.id;

-- name: GetGroupForUser :one
-- GetGroupForUser finds the group together with the user's role in its
-- workspace, in one query: the child-row pattern (see workspace.CheckRole).
-- pgx.ErrNoRows means there is no such group, or the user is not in its
-- workspace: the two must look the same.
SELECT g.id, g.workspace_id, m.role FROM resource_groups g
JOIN workspace_members m ON m.workspace_id = g.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE g.id = sqlc.arg(id);

-- name: RenameGroup :execrows
-- RenameGroup renames the group only when the user may edit its workspace
-- (owner or editor: keep this in step with Role.Can), so a bug in Go cannot
-- rename it. 0 rows means there is no such group in that workspace, or the
-- user may not rename it.
UPDATE resource_groups SET name = sqlc.arg(name)
WHERE resource_groups.id = sqlc.arg(id) AND resource_groups.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = resource_groups.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );

-- name: DeleteGroup :execrows
-- DeleteGroup deletes the group, and with it (ON DELETE CASCADE) its rows in
-- resource_group_items, only when the user may edit its workspace. The
-- resources themselves stay. 0 rows means there is no such group in that
-- workspace, or the user may not delete it.
DELETE FROM resource_groups
WHERE resource_groups.id = sqlc.arg(id) AND resource_groups.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = resource_groups.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );

-- name: LockGroup :one
-- LockGroup locks the group's row until the transaction ends, so changes to
-- its resources run one after the other. Like RenameGroup, it finds the row
-- only when the user may edit its workspace. Call it in a transaction.
-- pgx.ErrNoRows means there is no such group in that workspace, or the user
-- may not change it.
SELECT g.id FROM resource_groups g
WHERE g.id = sqlc.arg(id) AND g.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = g.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
FOR UPDATE OF g;

-- name: LockResourceInWorkspace :one
-- LockResourceInWorkspace finds the resource only when it belongs to the
-- workspace, and keeps it from being deleted until the transaction ends (FOR
-- KEY SHARE). pgx.ErrNoRows means there is no such resource, or it is another
-- workspace's: the two must look the same.
SELECT r.id FROM resources r
WHERE r.id = sqlc.arg(id) AND r.workspace_id = sqlc.arg(workspace_id)
FOR KEY SHARE;

-- name: AddResourceToGroup :execrows
-- AddResourceToGroup puts the resource in the group, only when the resource
-- has the same workspace_id as the group. One that is in the group already
-- adds no row (ON CONFLICT DO NOTHING), and neither does one of another
-- workspace. It checks no permission: call it after LockGroup, in the same
-- transaction.
INSERT INTO resource_group_items (group_id, resource_id)
SELECT g.id, r.id FROM resource_groups g
JOIN resources r ON r.workspace_id = g.workspace_id
WHERE g.id = sqlc.arg(group_id) AND r.id = sqlc.arg(resource_id)
ON CONFLICT DO NOTHING;

-- name: RemoveResourceFromGroup :execrows
-- RemoveResourceFromGroup takes the resource out of the group. One that is not
-- in it removes no row. It checks no permission: call it after LockGroup, in
-- the same transaction.
DELETE FROM resource_group_items
WHERE group_id = sqlc.arg(group_id) AND resource_id = sqlc.arg(resource_id);

-- name: TouchGroup :exec
-- TouchGroup marks the group as changed now, when its resources change.
UPDATE resource_groups SET updated_at = now() WHERE id = sqlc.arg(id);
