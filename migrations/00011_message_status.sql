-- +goose Up
-- The state of a message. An AI answer is 'streaming' while it is being
-- written, then 'complete'; 'failed' when the AI or the server failed, and
-- 'stopped' when the user stopped it or left. A user's message is always
-- 'complete', and so is every message saved before this migration.
-- error_code says why an answer failed, and is NULL when nothing went wrong.
ALTER TABLE messages
    ADD COLUMN status TEXT NOT NULL DEFAULT 'complete'
        CHECK (status IN ('streaming', 'complete', 'failed', 'stopped')),
    ADD COLUMN error_code TEXT
        CHECK (error_code IN ('rate_limited', 'unavailable', 'timeout', 'invalid_output',
                              'truncated', 'not_configured', 'interrupted', 'internal'));

-- At startup the server looks for the answers that were being written when
-- the last one stopped. Only those rows are in this index, so it stays tiny.
CREATE INDEX messages_streaming_idx ON messages (created_at) WHERE status = 'streaming';

-- +goose Down
DROP INDEX messages_streaming_idx;
ALTER TABLE messages
    DROP COLUMN error_code,
    DROP COLUMN status;
