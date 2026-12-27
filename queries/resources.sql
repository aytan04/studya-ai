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

-- name: GetResourceContentForUser :one
-- GetResourceContentForUser reads what GET /resources/:id/content shows,
-- with the user's role in the resource's workspace: the child-row pattern,
-- as in GetResourceForUser. pgx.ErrNoRows means there is no such resource,
-- or the user is not in its workspace. ai_ready: the resource has a Gemini
-- copy that has not expired. It is worked out here, so the copy's name and
-- URI never leave the database.
SELECT r.id, r.original_name, r.mime_type, r.extraction_status, r.extraction_error, r.content_html,
       COALESCE(r.gemini_file_uri IS NOT NULL AND r.gemini_expires_at > now(), false)::boolean AS ai_ready,
       m.role
FROM resources r
JOIN workspace_members m ON m.workspace_id = r.workspace_id AND m.user_id = sqlc.arg(user_id)
WHERE r.id = sqlc.arg(id);

-- name: DeleteResource :one
-- DeleteResource deletes the resource, and with it (ON DELETE CASCADE) its
-- links to workbenches and groups, only when the user may edit its workspace
-- (owner or editor: keep this in step with Role.Can), so a bug in Go cannot
-- delete it. It returns the storage key and the Gemini copy (NULL: none),
-- for deleting them next. pgx.ErrNoRows means there is no such resource in
-- that workspace, or the user may not delete it.
DELETE FROM resources
WHERE resources.id = sqlc.arg(id) AND resources.workspace_id = sqlc.arg(workspace_id)
  AND EXISTS (
      SELECT 1 FROM workspace_members m
      WHERE m.workspace_id = resources.workspace_id AND m.user_id = sqlc.arg(user_id)
        AND m.role IN ('owner', 'editor')
  )
RETURNING file_path, gemini_file_name, gemini_expires_at;

-- name: GetResourceForProcessing :one
-- GetResourceForProcessing reads what the processor and EnsureGeminiFile need
-- of a resource: its file and its Gemini copy. It checks no permission: they
-- work for the server, not for a user. pgx.ErrNoRows: the resource is gone.
SELECT id, workspace_id, file_path, mime_type, size_bytes, extraction_status,
       gemini_file_name, gemini_file_uri, gemini_expires_at
FROM resources
WHERE id = sqlc.arg(id);

-- name: ClaimResourceForExtraction :one
-- ClaimResourceForExtraction gives a pending resource to one worker: it
-- becomes 'processing', from now. pgx.ErrNoRows: it is not pending (any
-- more), because another worker took it, or it is done, or gone. It returns
-- the columns that GetResourceForProcessing does.
UPDATE resources
SET extraction_status = 'processing', processing_started_at = now()
WHERE id = sqlc.arg(id) AND extraction_status = 'pending'
RETURNING id, workspace_id, file_path, mime_type, size_bytes, extraction_status,
          gemini_file_name, gemini_file_uri, gemini_expires_at;

-- name: FinishResourceExtraction :execrows
-- FinishResourceExtraction records how the extraction of a claimed resource
-- went: the HTML and 'done', or 'failed' and a reason the user may see. Only
-- while the resource is still 'processing': 0 rows means it is not (it was
-- deleted, or set back by ResetStuckResources).
UPDATE resources
SET content_html = sqlc.narg(content_html), extraction_status = sqlc.arg(extraction_status),
    extraction_error = sqlc.narg(extraction_error), processing_started_at = NULL
WHERE id = sqlc.arg(id) AND extraction_status = 'processing';

-- name: ReleaseResourceExtraction :execrows
-- ReleaseResourceExtraction gives a claimed resource back, 'pending' again,
-- when the server stops in the middle of its job: the next start takes it.
UPDATE resources
SET extraction_status = 'pending', processing_started_at = NULL
WHERE id = sqlc.arg(id) AND extraction_status = 'processing';

-- name: ResetStuckResources :execrows
-- ResetStuckResources sets back to 'pending' the resources that have been
-- 'processing' since before started_before: a server stopped in the middle of
-- their jobs. One without a start time can only be such a resource too.
UPDATE resources
SET extraction_status = 'pending', processing_started_at = NULL
WHERE extraction_status = 'processing'
  AND (processing_started_at IS NULL OR processing_started_at < sqlc.arg(started_before));

-- name: ListResourcesToProcess :many
-- ListResourcesToProcess finds the resources that the processor still has
-- work on, at most limit: those whose text is pending, and with with_gemini
-- also those that have no Gemini copy and were uploaded after since (an
-- older one gets its copy when a feature needs it). The pending ones come
-- first, so that many files without a copy (while Gemini is down) cannot
-- fill the limit before a text that waits; each part is oldest first.
SELECT id FROM resources
WHERE extraction_status = 'pending'
   OR (sqlc.arg(with_gemini)::boolean AND gemini_file_uri IS NULL
       AND extraction_status IN ('done', 'failed', 'skipped') AND created_at > sqlc.arg(since))
ORDER BY extraction_status <> 'pending', id
LIMIT sqlc.arg('limit');

-- name: SaveResourceGeminiFile :execrows
-- SaveResourceGeminiFile records the resource's new Gemini copy, only when
-- the copy it replaces is still old_name (NULL: no copy). So of two uploads
-- at the same moment only one is recorded: 0 rows means the other one won,
-- or the resource is gone, and the caller deletes its own copy again.
UPDATE resources
SET gemini_file_name = sqlc.arg(gemini_file_name), gemini_file_uri = sqlc.arg(gemini_file_uri),
    gemini_expires_at = sqlc.arg(gemini_expires_at)
WHERE id = sqlc.arg(id) AND gemini_file_name IS NOT DISTINCT FROM sqlc.narg(old_name);

-- name: ListResourcesForAI :many
-- ListResourcesForAI lists the resources with these ids, of the workspace
-- only, with what an AI feature needs of each: its extraction status, its
-- file and its Gemini copy. It returns the columns of
-- GetResourceForProcessing, so each row converts to a resource.Resource for
-- EnsureGeminiFile. An id that does not exist, or that is another
-- workspace's, gives no row: so the number of rows tells whether every id
-- was right. Never send its rows to the client: file_path and the Gemini
-- copy are internal. It checks no membership: call workspace.Access.Require
-- first.
SELECT r.id, r.workspace_id, r.file_path, r.mime_type, r.size_bytes, r.extraction_status,
       r.gemini_file_name, r.gemini_file_uri, r.gemini_expires_at
FROM resources r
WHERE r.id = ANY(sqlc.arg(ids)::bigint[]) AND r.workspace_id = sqlc.arg(workspace_id)
ORDER BY r.id;
