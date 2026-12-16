-- +goose Up
CREATE TABLE workspaces (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    owner_id   BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX workspaces_owner_id_idx ON workspaces (owner_id);

CREATE TRIGGER workspaces_set_updated_at
    BEFORE UPDATE ON workspaces
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The owner has a row here too (role 'owner'), so one lookup by
-- (workspace_id, user_id) tells whether a user is in a workspace and as what.
-- The app adds it in the same transaction that creates the workspace.
CREATE TABLE workspace_members (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role         TEXT        NOT NULL CHECK (role IN ('owner', 'editor', 'member')),
    joined_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, user_id)
);

-- The UNIQUE index above already serves lookups by workspace_id.
CREATE INDEX workspace_members_user_id_idx ON workspace_members (user_id);

CREATE TABLE workspace_invites (
    id            BIGSERIAL PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    email         TEXT        NOT NULL,
    role          TEXT        NOT NULL CHECK (role IN ('editor', 'member')),
    invited_by_id BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    status        TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'accepted', 'revoked')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One pending invite per workspace and email, in any letter case. Accepted and
-- revoked invites stay as history, so the same email can be invited again.
CREATE UNIQUE INDEX workspace_invites_pending_email_idx
    ON workspace_invites (workspace_id, lower(email))
    WHERE status = 'pending';

-- +goose Down
DROP TABLE workspace_invites;
DROP TABLE workspace_members;
DROP TABLE workspaces;
