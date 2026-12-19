-- +goose Up
CREATE TABLE flashcard_sets (
    id            BIGSERIAL PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    title         TEXT        NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    description   TEXT        NOT NULL DEFAULT '',
    created_by_id BIGINT      NULL REFERENCES users (id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX flashcard_sets_workspace_id_idx ON flashcard_sets (workspace_id);

CREATE TRIGGER flashcard_sets_set_updated_at
    BEFORE UPDATE ON flashcard_sets
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE flashcards (
    id         BIGSERIAL PRIMARY KEY,
    set_id     BIGINT      NOT NULL REFERENCES flashcard_sets (id) ON DELETE CASCADE,
    front      TEXT        NOT NULL,
    back       TEXT        NOT NULL,
    position   INTEGER     NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Also serves lookups by set_id alone.
CREATE INDEX flashcards_set_id_position_idx ON flashcards (set_id, position);

CREATE TRIGGER flashcards_set_updated_at
    BEFORE UPDATE ON flashcards
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE flashcards;
DROP TABLE flashcard_sets;
