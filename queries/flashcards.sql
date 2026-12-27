-- name: CreateFlashcardSet :one
-- CreateFlashcardSet inserts the set, only when the user may edit the
-- workspace (owner or editor: keep this in step with Role.Can), so a bug in
-- Go cannot make one. FOR KEY SHARE keeps the workspace from being deleted
-- until the transaction ends, but lets other sets be made meanwhile. Call it
-- in a transaction, before CreateFlashcard. pgx.ErrNoRows means there is no
-- such workspace, or the user may not edit it.
INSERT INTO flashcard_sets (workspace_id, title, description, created_by_id)
SELECT w.id, sqlc.arg(title)::text, sqlc.arg(description)::text, sqlc.arg(user_id)::bigint
FROM workspaces w
WHERE w.id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = w.id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
FOR KEY SHARE OF w
RETURNING *;

-- name: CreateFlashcard :one
-- CreateFlashcard inserts one card of the set, at position. It checks no
-- permission: call it after CreateFlashcardSet or LockFlashcardSet, in the
-- same transaction.
INSERT INTO flashcards (set_id, front, back, position)
VALUES (sqlc.arg(set_id), sqlc.arg(front), sqlc.arg(back), sqlc.arg('position'))
RETURNING *;

-- name: ListFlashcardSets :many
-- ListFlashcardSets returns the sets of the workspace, each with how many
-- cards it has, the most recently changed first. It checks no membership:
-- call workspace.Access.Require first.
SELECT fs.*,
       (SELECT count(*) FROM flashcards f WHERE f.set_id = fs.id) AS card_count
FROM flashcard_sets fs
WHERE fs.workspace_id = sqlc.arg(workspace_id)
ORDER BY fs.updated_at DESC, fs.id DESC;

-- name: GetFlashcardSetForUser :one
-- GetFlashcardSetForUser finds the set, with how many cards it has, together
-- with the user's role in its workspace, in one query: the child-row pattern
-- (see workspace.CheckRole). pgx.ErrNoRows means there is no such set, or
-- the user is not in its workspace: the two must look the same.
SELECT fs.*, m.role,
       (SELECT count(*) FROM flashcards f WHERE f.set_id = fs.id) AS card_count
FROM flashcard_sets fs
JOIN workspace_members m ON m.workspace_id = fs.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE fs.id = sqlc.arg(id);

-- name: ListFlashcards :many
-- ListFlashcards returns the cards of the set in their order: by position,
-- then by id, so that two cards with the same position always come in the
-- same order. It checks no membership: use GetFlashcardSetForUser first.
SELECT * FROM flashcards
WHERE set_id = sqlc.arg(set_id)
ORDER BY position, id;

-- name: UpdateFlashcardSet :one
-- UpdateFlashcardSet writes the title and the description of the set, only
-- when the user may edit its workspace (owner or editor: keep this in step
-- with Role.Can), so a bug in Go cannot change it. It returns the set with
-- how many cards it has. pgx.ErrNoRows means there is no such set, or the
-- user may not change it.
UPDATE flashcard_sets SET title = sqlc.arg(title), description = sqlc.arg(description)
WHERE flashcard_sets.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = flashcard_sets.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING *, (SELECT count(*) FROM flashcards f WHERE f.set_id = flashcard_sets.id) AS card_count;

-- name: DeleteFlashcardSet :execrows
-- DeleteFlashcardSet deletes the set, and with it (ON DELETE CASCADE) its
-- cards, only when the user may edit its workspace (owner or editor: keep
-- this in step with Role.Can), so a bug in Go cannot delete it. 0 rows means
-- there is no such set, or the user may not delete it.
DELETE FROM flashcard_sets
WHERE flashcard_sets.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = flashcard_sets.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  );

-- name: LockFlashcardSet :one
-- LockFlashcardSet marks the set as changed now, and so locks its row until
-- the transaction ends, only when the user may edit its workspace (owner or
-- editor: keep this in step with Role.Can). Every change of a set's cards
-- calls it first, in its transaction: so two changes of one set run one
-- after the other, also in a set that has no card yet, and never mix their
-- positions. pgx.ErrNoRows means there is no such set, or the user may not
-- change it.
UPDATE flashcard_sets SET updated_at = now()
WHERE flashcard_sets.id = sqlc.arg(id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = flashcard_sets.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING id;

-- name: GetFlashcardForUser :one
-- GetFlashcardForUser finds the card together with its set's workspace and
-- the user's role in it, in one query: the child-row pattern (see
-- workspace.CheckRole), through the card's set. pgx.ErrNoRows means there is
-- no such card, or the user is not in its workspace: the two must look the
-- same.
SELECT f.*, fs.workspace_id, m.role
FROM flashcards f
JOIN flashcard_sets fs ON fs.id = f.set_id
JOIN workspace_members m ON m.workspace_id = fs.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE f.id = sqlc.arg(id);

-- name: GetFlashcard :one
-- GetFlashcard returns the card as it is now. It checks no membership: call
-- it after GetFlashcardForUser or LockFlashcardSet.
SELECT * FROM flashcards WHERE id = sqlc.arg(id);

-- name: UpdateFlashcard :one
-- UpdateFlashcard writes the front and the back of the set's card. It checks
-- no permission: call it after LockFlashcardSet, in the same transaction.
-- pgx.ErrNoRows means the set has no such card.
UPDATE flashcards SET front = sqlc.arg(front), back = sqlc.arg(back)
WHERE flashcards.id = sqlc.arg(id) AND flashcards.set_id = sqlc.arg(set_id)
RETURNING *;

-- name: SetFlashcardPositions :exec
-- SetFlashcardPositions numbers the set's cards in the order of ids: the
-- first gets position 0, the next 1, and so on. It writes only the cards
-- whose position changes, so that the others keep their updated_at. It
-- checks no permission: call it after LockFlashcardSet, in the same
-- transaction.
UPDATE flashcards f SET position = (o.ord - 1)::integer
FROM unnest(sqlc.arg(ids)::bigint[]) WITH ORDINALITY AS o (id, ord)
WHERE f.id = o.id AND f.set_id = sqlc.arg(set_id) AND f.position <> (o.ord - 1)::integer;

-- name: DeleteFlashcard :execrows
-- DeleteFlashcard deletes the set's card. The other cards keep their
-- positions: a gap is fine, as the cards are listed by position, then id. It
-- checks no permission: call it after LockFlashcardSet, in the same
-- transaction. 0 rows means the set has no such card.
DELETE FROM flashcards WHERE flashcards.id = sqlc.arg(id) AND flashcards.set_id = sqlc.arg(set_id);
