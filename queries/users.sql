-- name: CreateUser :one
INSERT INTO users (email, password_hash, name)
VALUES (sqlc.arg(email), sqlc.narg(password_hash), sqlc.arg(name))
RETURNING *;

-- name: CreateGoogleUser :one
-- CreateGoogleUser creates an account that signs in with Google only, so it has no password.
INSERT INTO users (email, name, google_id)
VALUES (sqlc.arg(email), sqlc.arg(name), sqlc.arg(google_id)::text)
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM users
WHERE id = sqlc.arg(id);

-- name: GetUserByEmail :one
-- GetUserByEmail ignores letter case. lower() on both sides lets Postgres use users_email_lower_idx.
SELECT * FROM users
WHERE lower(email) = lower(sqlc.arg(email)::text);

-- name: GetUserByGoogleID :one
SELECT * FROM users
WHERE google_id = sqlc.arg(google_id)::text;

-- name: EmailExists :one
-- EmailExists ignores letter case, like the unique index on lower(email).
SELECT EXISTS (
    SELECT 1 FROM users
    WHERE lower(email) = lower(sqlc.arg(email)::text)
);

-- name: LinkGoogleAccount :one
-- LinkGoogleAccount connects a Google account to an existing user, for example
-- one who registered with a password and later signs in with Google.
UPDATE users SET google_id = sqlc.arg(google_id)::text
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetRefreshTokenHash :exec
-- SetRefreshTokenHash stores the hash of a new session's refresh token, which
-- ends the previous session. NULL ends the session without a new one (logout).
UPDATE users SET refresh_token_hash = sqlc.narg(refresh_token_hash)
WHERE id = sqlc.arg(id);

-- name: RotateRefreshTokenHash :execrows
-- RotateRefreshTokenHash replaces old_hash with new_hash only while old_hash is
-- still the stored one (compare-and-swap), so a refresh token works once even
-- when two requests race. 0 rows changed means the token was already used or
-- the session ended.
UPDATE users SET refresh_token_hash = sqlc.arg(new_hash)::text
WHERE id = sqlc.arg(id) AND refresh_token_hash = sqlc.arg(old_hash)::text;

-- name: UpdatePassword :one
-- UpdatePassword also clears refresh_token_hash: a new password logs out
-- everywhere. It returns the user, or pgx.ErrNoRows if there is none.
UPDATE users SET password_hash = sqlc.arg(password_hash)::text, refresh_token_hash = NULL
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: UpdateUserName :one
UPDATE users SET name = sqlc.arg(name)
WHERE id = sqlc.arg(id)
RETURNING *;
