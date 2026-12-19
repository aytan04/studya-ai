-- +goose Up
CREATE TABLE users (
    id                 BIGSERIAL PRIMARY KEY,
    email              TEXT        NOT NULL,
    password_hash      TEXT        NULL, -- NULL for Google-only accounts
    name               TEXT        NOT NULL DEFAULT '',
    google_id          TEXT        UNIQUE NULL,
    refresh_token_hash TEXT        NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX users_email_lower_idx ON users (lower(email));

-- +goose Down
DROP TABLE users;
