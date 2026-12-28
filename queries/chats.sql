-- name: LockMemberForChat :one
-- LockMemberForChat finds the user's member row in the workspace of the
-- workbench, and locks it until the transaction ends: so two CreateChat of
-- the same user run one after the other, and the limit of chats holds.
-- Other users make chats meanwhile. It is the membership rule again, in
-- SQL: any role may chat. FOR KEY SHARE keeps the workbench from being
-- deleted until the transaction ends. Call it in a transaction, before
-- CountChats. pgx.ErrNoRows means there is no such workbench, or the user
-- is not in its workspace.
SELECT m.id FROM workspace_members m
JOIN workbenches w ON w.workspace_id = m.workspace_id
WHERE w.id = sqlc.arg(workbench_id) AND m.user_id = sqlc.arg(user_id)
FOR NO KEY UPDATE OF m
FOR KEY SHARE OF w;

-- name: CountChats :one
-- CountChats counts the user's chats in the workbench, for the limit.
SELECT count(*) FROM chats
WHERE chats.workbench_id = sqlc.arg(workbench_id) AND chats.user_id = sqlc.arg(user_id);

-- name: CreateChat :one
-- CreateChat inserts the chat. It checks nothing: call LockMemberForChat and
-- CountChats first, in the same transaction.
INSERT INTO chats (workbench_id, user_id, title)
VALUES (sqlc.arg(workbench_id), sqlc.arg(user_id), sqlc.arg(title))
RETURNING *;

-- name: ListChats :many
-- ListChats returns the user's chats in the workbench, most recently updated
-- first, each with how many messages it has and when its newest one came
-- (NULL when it has none). Only the user's own: a chat is private, even to
-- the workspace's owner. It checks no membership: use GetWorkbenchForUser
-- first.
SELECT c.*,
       (SELECT count(*) FROM messages msg WHERE msg.chat_id = c.id) AS message_count,
       newest.created_at AS last_message_at
FROM chats c
LEFT JOIN messages newest ON newest.id = (SELECT max(msg.id) FROM messages msg WHERE msg.chat_id = c.id)
WHERE c.workbench_id = sqlc.arg(workbench_id) AND c.user_id = sqlc.arg(user_id)
ORDER BY c.updated_at DESC, c.id DESC;

-- name: GetChatForUser :one
-- GetChatForUser finds the chat together with the user's role in its
-- workspace, in one query: the child-row pattern (see workspace.CheckRole),
-- with one more rule: the chat must be the user's own. pgx.ErrNoRows means
-- there is no such chat, or it is someone else's, or the user is not (or no
-- longer) in its workspace: all must look the same. It counts the messages
-- as ListChats does.
SELECT c.*, m.role,
       (SELECT count(*) FROM messages msg WHERE msg.chat_id = c.id) AS message_count,
       newest.created_at AS last_message_at
FROM chats c
JOIN workbenches w ON w.id = c.workbench_id
JOIN workspace_members m ON m.workspace_id = w.workspace_id AND m.user_id = sqlc.arg(user_id)
LEFT JOIN messages newest ON newest.id = (SELECT max(msg.id) FROM messages msg WHERE msg.chat_id = c.id)
WHERE c.id = sqlc.arg(id) AND c.user_id = sqlc.arg(user_id);

-- name: ListMessages :many
-- ListMessages returns the newest messages of the chat whose id is below
-- before, at most limit of them, newest first: the service turns the page
-- around. The index on (chat_id, id) finds them without a sort. It checks
-- nothing: use GetChatForUser first.
SELECT * FROM messages
WHERE messages.chat_id = sqlc.arg(chat_id) AND messages.id < sqlc.arg(before)
ORDER BY messages.id DESC
LIMIT sqlc.arg('limit');

-- name: MarkInterruptedMessages :execrows
-- MarkInterruptedMessages marks the AI answers that a stopped server left
-- half written: 'failed', with error_code 'interrupted'. Only those older
-- than older_than_seconds: a younger one may still be written, by the old
-- server of a deploy, which runs for a moment beside the new one. The
-- partial index messages_streaming_idx finds them.
UPDATE messages
SET status = 'failed', error_code = 'interrupted'
WHERE messages.status = 'streaming'
  AND messages.created_at < now() - sqlc.arg(older_than_seconds)::int * interval '1 second';

-- name: DeleteChat :execrows
-- DeleteChat deletes the chat, and with it (ON DELETE CASCADE) its
-- messages, only when it is the user's own and the user is still in its
-- workspace: the rule of GetChatForUser again, in SQL, so a bug in Go cannot
-- delete someone else's chat. 0 rows means there is no such chat for the
-- user.
DELETE FROM chats
WHERE chats.id = sqlc.arg(id) AND chats.user_id = sqlc.arg(user_id)
  AND EXISTS (
      SELECT 1 FROM workbenches w
      JOIN workspace_members m ON m.workspace_id = w.workspace_id
      WHERE w.id = chats.workbench_id AND m.user_id = sqlc.arg(user_id)
  );
