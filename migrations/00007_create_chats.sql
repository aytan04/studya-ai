-- +goose Up
CREATE TABLE chats (
    id           BIGSERIAL PRIMARY KEY,
    workbench_id BIGINT      NOT NULL REFERENCES workbenches (id) ON DELETE CASCADE,
    user_id      BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title        TEXT        NOT NULL DEFAULT 'New chat' CHECK (length(title) BETWEEN 1 AND 200),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Also serves lookups by workbench_id alone.
CREATE INDEX chats_workbench_id_user_id_idx ON chats (workbench_id, user_id);

CREATE TRIGGER chats_set_updated_at
    BEFORE UPDATE ON chats
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE messages (
    id         BIGSERIAL PRIMARY KEY,
    chat_id    BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    role       TEXT        NOT NULL CHECK (role IN ('user', 'assistant')),
    content    TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Reads a chat's messages in order, and pages through them by id, without a sort.
CREATE INDEX messages_chat_id_id_idx ON messages (chat_id, id);

-- +goose Down
DROP TABLE messages;
DROP TABLE chats;
