-- +goose Up
-- One answer row per question per quiz attempt. Collapse pre-existing
-- duplicates (keep the latest) before adding the unique index.
DELETE FROM attempts
WHERE id NOT IN (
    SELECT MAX(id) FROM attempts GROUP BY quiz_attempt_id, question_id
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_attempts_quiz_attempt_question
    ON attempts (quiz_attempt_id, question_id);

-- +goose Down
DROP INDEX IF EXISTS idx_attempts_quiz_attempt_question;
