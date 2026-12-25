-- Work state schema, version 20 (IMPL-070 B9, D-131: answers a question for the person offers as buttons). One column is added to
-- an existing table and a local migration is never undone: a build that predates this step refuses a database at version 20, so the
-- host copies the database file before it applies the step (migrate.go). A database written before this step loads the same
-- states (a question has no offers), and the journal payloads of existing works encode as they did.

-- The answers a question for the person offers (work.Question.Options): a JSON array of {"Label","Value"} in the order the asker
-- listed them. The empty text is "none", and the store never writes an empty array. The offers are written with the question,
-- once, like its text.
ALTER TABLE questions ADD COLUMN options TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 20;
