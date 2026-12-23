-- +goose Up
-- Invites are sent by email. The link in the email carries a secret token.
-- The table keeps only token_hash, the SHA-256 of that token in hex, so
-- someone who reads the table still cannot use a link: the token itself is
-- never stored.
--
-- The new columns allow NULL, because rows that already exist have no values
-- for them. The app fills token_hash and expires_at for every new invite.
ALTER TABLE workspace_invites
    -- UNIQUE also makes the index that finds the invite of a link.
    ADD COLUMN token_hash     TEXT        UNIQUE,
    -- 7 days after the invite is sent.
    ADD COLUMN expires_at     TIMESTAMPTZ,
    -- Who accepted the invite, and when. If that user is deleted, the invite
    -- stays as history, with accepted_by_id NULL. No index: nothing looks
    -- invites up by it (like created_by_id in 00004).
    ADD COLUMN accepted_by_id BIGINT      REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN accepted_at    TIMESTAMPTZ;

-- +goose Down
ALTER TABLE workspace_invites
    DROP COLUMN accepted_at,
    DROP COLUMN accepted_by_id,
    DROP COLUMN expires_at,
    DROP COLUMN token_hash;
