-- +goose Up
CREATE TABLE questions (
    id             BIGSERIAL PRIMARY KEY,
    workbench_id   BIGINT      NOT NULL REFERENCES workbenches (id) ON DELETE CASCADE,
    type           TEXT        NOT NULL CHECK (type IN ('multiple_choice', 'true_false', 'short_answer')),
    difficulty     TEXT        NOT NULL DEFAULT 'medium' CHECK (difficulty IN ('easy', 'medium', 'hard')),
    text           TEXT        NOT NULL,
    options        JSONB       NOT NULL DEFAULT '[]',
    correct_answer TEXT        NOT NULL,
    explanation    TEXT        NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX questions_workbench_id_idx ON questions (workbench_id);

CREATE TRIGGER questions_set_updated_at
    BEFORE UPDATE ON questions
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE quizzes (
    id            BIGSERIAL PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    title         TEXT        NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    created_by_id BIGINT      NULL REFERENCES users (id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX quizzes_workspace_id_idx ON quizzes (workspace_id);

CREATE TABLE quiz_questions (
    quiz_id     BIGINT  NOT NULL REFERENCES quizzes (id) ON DELETE CASCADE,
    question_id BIGINT  NOT NULL REFERENCES questions (id) ON DELETE CASCADE,
    position    INTEGER NOT NULL,
    PRIMARY KEY (quiz_id, question_id)
);

-- The primary key serves lookups by quiz_id. Deleting a question (or its whole
-- workbench) finds the rows to delete by question_id.
CREATE INDEX quiz_questions_question_id_idx ON quiz_questions (question_id);

CREATE TABLE quiz_attempts (
    id           BIGSERIAL PRIMARY KEY,
    quiz_id      BIGINT      NOT NULL REFERENCES quizzes (id) ON DELETE CASCADE,
    user_id      BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    score        INTEGER     NOT NULL CHECK (score >= 0),
    total        INTEGER     NOT NULL CHECK (total >= 0),
    submitted_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Not unique: a user can take the same quiz more than once.
CREATE INDEX quiz_attempts_quiz_id_user_id_idx ON quiz_attempts (quiz_id, user_id);

CREATE TABLE attempt_answers (
    id          BIGSERIAL PRIMARY KEY,
    attempt_id  BIGINT  NOT NULL REFERENCES quiz_attempts (id) ON DELETE CASCADE,
    question_id BIGINT  NOT NULL REFERENCES questions (id) ON DELETE CASCADE,
    answer      TEXT    NOT NULL,
    is_correct  BOOLEAN NOT NULL,
    UNIQUE (attempt_id, question_id)
);

-- The UNIQUE index serves lookups by attempt_id. Deleting a question finds
-- the rows to delete by question_id.
CREATE INDEX attempt_answers_question_id_idx ON attempt_answers (question_id);

-- +goose Down
DROP TABLE attempt_answers;
DROP TABLE quiz_attempts;
DROP TABLE quiz_questions;
DROP TABLE quizzes;
DROP TABLE questions;
