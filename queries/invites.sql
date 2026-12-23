-- name: GetWorkspaceName :one
-- GetWorkspaceName is for the invite emails. pgx.ErrNoRows means there is no
-- such workspace.
SELECT name FROM workspaces WHERE id = sqlc.arg(id);

-- name: CreateAcceptedInvite :one
-- CreateAcceptedInvite records a user the owner added straight away, who
-- needed no link: the row has no token, and is accepted already.
INSERT INTO workspace_invites (workspace_id, email, role, invited_by_id, status, accepted_by_id, accepted_at)
VALUES (sqlc.arg(workspace_id), sqlc.arg(email), sqlc.arg(role), sqlc.arg(invited_by_id), 'accepted',
        sqlc.arg(accepted_by_id)::bigint, now())
RETURNING *;

-- name: RevokePendingInvite :exec
-- RevokePendingInvite stops the link of the email's pending invite to the
-- workspace, if there is one, when the user gets in another way.
UPDATE workspace_invites SET status = 'revoked'
WHERE workspace_id = sqlc.arg(workspace_id) AND lower(email) = lower(sqlc.arg(email)::text)
  AND status = 'pending';

-- name: UpsertPendingInvite :one
-- UpsertPendingInvite creates the email's pending invite to the workspace, or,
-- if it has one already, gives it the new token, expiry and role: the old link
-- stops working. The unique index on pending invites makes the two one step,
-- so two invites at once cannot make two rows.
INSERT INTO workspace_invites (workspace_id, email, role, invited_by_id, token_hash, expires_at)
VALUES (sqlc.arg(workspace_id), sqlc.arg(email), sqlc.arg(role), sqlc.arg(invited_by_id),
        sqlc.arg(token_hash)::text, sqlc.arg(expires_at)::timestamptz)
ON CONFLICT (workspace_id, lower(email)) WHERE status = 'pending'
DO UPDATE SET role = EXCLUDED.role, token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at
RETURNING *;

-- name: GetInviteByTokenHashForUpdate :one
-- GetInviteByTokenHashForUpdate finds the invite of a link and locks its row
-- until the transaction ends: a second request with the same link waits, and
-- then finds the invite as the first one left it. Call it in a transaction.
-- pgx.ErrNoRows means no invite has this token.
SELECT * FROM workspace_invites
WHERE token_hash = sqlc.arg(token_hash)::text
FOR UPDATE;

-- name: AddMemberIfAbsent :exec
-- AddMemberIfAbsent makes the user a member with role, unless they are one
-- already: then their row, and role, stay as they are.
INSERT INTO workspace_members (workspace_id, user_id, role)
VALUES (sqlc.arg(workspace_id), sqlc.arg(user_id), sqlc.arg(role))
ON CONFLICT (workspace_id, user_id) DO NOTHING;

-- name: MarkInviteAccepted :execrows
-- MarkInviteAccepted only changes a pending invite, so even a bug in Go cannot
-- accept an invite twice. 0 rows means it was not pending.
UPDATE workspace_invites
SET status = 'accepted', accepted_by_id = sqlc.arg(accepted_by_id)::bigint, accepted_at = now()
WHERE id = sqlc.arg(id) AND status = 'pending';
