-- +goose Up
-- The messages of the public contact form (POST /contact). Anyone can write
-- one, signed in or not, so no column points at a user. The lengths are the
-- form's limits, which the API checks after trimming the spaces.
--
-- ip is the client IP that sent the message (see TRUSTED_PROXIES), NULL when
-- the server could not tell. status says whether the email to the team's
-- inbox went out: 'pending' until the background job has tried, then 'sent'
-- or 'failed'.
CREATE TABLE contact_messages (
    id         BIGSERIAL   PRIMARY KEY,
    name       TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    email      TEXT        NOT NULL CHECK (length(email) BETWEEN 1 AND 254),
    subject    TEXT        NOT NULL CHECK (length(subject) BETWEEN 1 AND 200),
    message    TEXT        NOT NULL CHECK (length(message) BETWEEN 10 AND 5000),
    ip         TEXT,
    status     TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- For reading the newest messages first, and for deleting old ones later.
CREATE INDEX contact_messages_created_at_idx ON contact_messages (created_at);

-- +goose Down
DROP TABLE contact_messages;
