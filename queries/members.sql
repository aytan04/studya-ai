-- name: ListMembers :many
-- ListMembers returns the members of the workspace, with their name and email:
-- the owner first, then the others in the order they joined (by id, for those
-- who joined at the same moment). It checks no membership: call
-- workspace.Access.Require first.
SELECT m.id, m.user_id, u.name, u.email, m.role, m.joined_at
FROM workspace_members m
JOIN users u ON u.id = m.user_id
WHERE m.workspace_id = sqlc.arg(workspace_id)
ORDER BY (m.role = 'owner') DESC, m.joined_at, m.id;

-- name: GetMember :one
-- GetMember returns one member, as ListMembers does, by its member id (not its
-- user id). The workspace id must match too, so the id of a member of another
-- workspace finds nothing. pgx.ErrNoRows means there is no such member in this
-- workspace.
SELECT m.id, m.user_id, u.name, u.email, m.role, m.joined_at
FROM workspace_members m
JOIN users u ON u.id = m.user_id
WHERE m.id = sqlc.arg(id) AND m.workspace_id = sqlc.arg(workspace_id);

-- name: UpdateMemberRole :one
-- UpdateMemberRole gives the member a new role. It never changes the owner's
-- row, and never makes anyone an owner, so even a bug in Go cannot change the
-- owner or add a second one. pgx.ErrNoRows means there is no such member in
-- this workspace, the member is the owner, or the new role is owner.
UPDATE workspace_members SET role = sqlc.arg(role)
WHERE id = sqlc.arg(id) AND workspace_id = sqlc.arg(workspace_id)
  AND role <> 'owner'
  AND sqlc.arg(role) IN ('editor', 'member')
RETURNING *;

-- name: DeleteMember :execrows
-- DeleteMember removes the member from the workspace. It never deletes the
-- owner's row, so even a bug in Go cannot remove the owner. 0 rows means there
-- is no such member in this workspace, or the member is the owner.
DELETE FROM workspace_members
WHERE id = sqlc.arg(id) AND workspace_id = sqlc.arg(workspace_id) AND role <> 'owner';

-- name: DeleteOwnMembership :execrows
-- DeleteOwnMembership takes the user out of the workspace when they leave it.
-- It never deletes the owner's row: the owner cannot leave. 0 rows means the
-- user is not a member of the workspace, or is its owner.
DELETE FROM workspace_members
WHERE workspace_id = sqlc.arg(workspace_id) AND user_id = sqlc.arg(user_id) AND role <> 'owner';
