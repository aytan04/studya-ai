-- +goose Up
CREATE TABLE workbenches (
    id            BIGSERIAL PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    name          TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    created_by_id BIGINT      NULL REFERENCES users (id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX workbenches_workspace_id_idx ON workbenches (workspace_id);

CREATE TRIGGER workbenches_set_updated_at
    BEFORE UPDATE ON workbenches
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Uploaded files.
CREATE TABLE resources (
    id                BIGSERIAL PRIMARY KEY,
    workspace_id      BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    uploaded_by_id    BIGINT      NULL REFERENCES users (id) ON DELETE SET NULL,
    original_name     TEXT        NOT NULL,
    file_path         TEXT        NOT NULL,
    mime_type         TEXT        NOT NULL,
    size_bytes        BIGINT      NOT NULL CHECK (size_bytes >= 0),
    -- Set once the file is uploaded to the Gemini Files API, which deletes it at gemini_expires_at.
    gemini_file_name  TEXT        NULL,
    gemini_file_uri   TEXT        NULL,
    gemini_expires_at TIMESTAMPTZ NULL,
    content_html      TEXT        NULL, -- text extracted from a PDF
    extraction_status TEXT        NOT NULL DEFAULT 'pending'
        CHECK (extraction_status IN ('pending', 'processing', 'done', 'failed', 'skipped')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX resources_workspace_id_idx ON resources (workspace_id);

CREATE TABLE workbench_resources (
    workbench_id BIGINT NOT NULL REFERENCES workbenches (id) ON DELETE CASCADE,
    resource_id  BIGINT NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
    PRIMARY KEY (workbench_id, resource_id)
);

-- The primary key already serves lookups by workbench_id.
CREATE INDEX workbench_resources_resource_id_idx ON workbench_resources (resource_id);

CREATE TABLE resource_groups (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    name         TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX resource_groups_workspace_id_idx ON resource_groups (workspace_id);

CREATE TRIGGER resource_groups_set_updated_at
    BEFORE UPDATE ON resource_groups
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE resource_group_items (
    group_id    BIGINT NOT NULL REFERENCES resource_groups (id) ON DELETE CASCADE,
    resource_id BIGINT NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, resource_id)
);

-- The primary key already serves lookups by group_id.
CREATE INDEX resource_group_items_resource_id_idx ON resource_group_items (resource_id);

-- +goose Down
DROP TABLE resource_group_items;
DROP TABLE resource_groups;
DROP TABLE workbench_resources;
DROP TABLE resources;
DROP TABLE workbenches;
