-- Work state schema, version 22 (IMPL-071 N31: a service result is told by its typed origin, not by its text). One column is added
-- to an existing table and a local migration is never undone: a build that predates this step refuses a database at version 22, so
-- the host copies the database file before it applies the step (migrate.go). A database written before this step loads the same
-- states: no result has a service action, so every result reads as the words of a participant.

-- The word of the action of the representative whose one-line service result the text is (work.Result.ServiceAction); the empty
-- text is "none". It is written with the result, once, like its text.
ALTER TABLE results ADD COLUMN service_action TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 22;
