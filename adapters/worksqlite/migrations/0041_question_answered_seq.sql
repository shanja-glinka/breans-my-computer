-- Work state schema, version 41 (IMPL-072 A5 step 1; review of the live fixes of 17 November, P2): the order of the answers of a person is
-- the order in which they were linked to their questions. Only a column is added, and a local migration is never undone: a build that
-- predates this step refuses a database at version 41, so the host copies the database file before it applies the step (migrate.go). A row
-- written before keeps 0: such an answer is ordered by the sequence of its message, as before.

-- The sequence of the question_answered event that linked the answer of the question (work.Question.AnsweredSeq); 0 while it is open.
-- Written once, together with answer_message_id.
ALTER TABLE questions ADD COLUMN answered_seq INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 41;
