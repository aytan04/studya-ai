-- +goose Up
-- Each answer of a quiz attempt keeps a copy of its question, as it was when
-- the attempt was graded. A question can change after that: an edit (PATCH
-- /questions/:id) and a regeneration (POST /questions/:id/regenerate) write
-- over it in place, with the same id. It can also be deleted. Without the
-- copy, an old attempt would show the new question next to its old mark, or
-- lose the answer.
--
-- question_id still points to the question while it exists. When the
-- question is deleted, question_id becomes NULL (ON DELETE SET NULL), and the
-- answer stays, with its copy. UNIQUE (attempt_id, question_id) stays: NULLs
-- never clash with each other.
--
-- The new columns have defaults, because rows that already exist have no
-- values for them. The app fills every column of each new answer.
ALTER TABLE attempt_answers
    DROP CONSTRAINT attempt_answers_question_id_fkey,
    ALTER COLUMN question_id DROP NOT NULL,
    ADD CONSTRAINT attempt_answers_question_id_fkey
        FOREIGN KEY (question_id) REFERENCES questions (id) ON DELETE SET NULL,
    -- The question's place in the quiz (quiz_questions.position).
    ADD COLUMN position         INTEGER NOT NULL DEFAULT 0,
    -- The copy of the question. '' only in rows older than this migration.
    ADD COLUMN question_type    TEXT    NOT NULL DEFAULT ''
        CHECK (question_type IN ('', 'multiple_choice', 'true_false', 'short_answer')),
    ADD COLUMN question_text    TEXT    NOT NULL DEFAULT '',
    ADD COLUMN question_options JSONB   NOT NULL DEFAULT '[]',
    ADD COLUMN correct_answer   TEXT    NOT NULL DEFAULT '',
    ADD COLUMN explanation      TEXT    NOT NULL DEFAULT '',
    -- false when the user skipped the question.
    ADD COLUMN answered         BOOLEAN NOT NULL DEFAULT true;

-- The share of right answers, from 0 to 100: the best attempt is the one
-- with the highest percentage.
ALTER TABLE quiz_attempts
    ADD COLUMN percentage INTEGER NOT NULL DEFAULT 0 CHECK (percentage BETWEEN 0 AND 100);

-- The attempts of a quiz, newest first.
CREATE INDEX quiz_attempts_quiz_id_submitted_at_idx ON quiz_attempts (quiz_id, submitted_at DESC);

-- +goose Down
-- Down DELETES every answer whose question was deleted (question_id NULL):
-- the old foreign key (NOT NULL, ON DELETE CASCADE) cannot hold such a row.
-- The attempts themselves stay, with their score and total.
DROP INDEX quiz_attempts_quiz_id_submitted_at_idx;

ALTER TABLE quiz_attempts DROP COLUMN percentage;

DELETE FROM attempt_answers WHERE question_id IS NULL;

ALTER TABLE attempt_answers
    DROP COLUMN answered,
    DROP COLUMN explanation,
    DROP COLUMN correct_answer,
    DROP COLUMN question_options,
    DROP COLUMN question_text,
    DROP COLUMN question_type,
    DROP COLUMN position,
    DROP CONSTRAINT attempt_answers_question_id_fkey,
    ALTER COLUMN question_id SET NOT NULL,
    ADD CONSTRAINT attempt_answers_question_id_fkey
        FOREIGN KEY (question_id) REFERENCES questions (id) ON DELETE CASCADE;
