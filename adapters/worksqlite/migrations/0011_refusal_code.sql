-- Work state schema, version 11 (IMPL-067 B5, after B4: the model sees why its action was refused). Only a column is added,
-- and a local migration is never undone: a build that predates this step refuses a database at version 11, so the host
-- copies the database file before it applies the step (migrate.go). The column defaults to the empty string, which reads as
-- "no refusal", so a database written before this step loads the same attempts and the journal payloads of existing works
-- encode as they did (the payload of an attempt leaves the member out when it is empty).

-- The code of the refusal of the domain that made the action of the attempt an invalid output (work.Attempt.RefusalCode);
-- the failure reason stays invalid_action_output.
ALTER TABLE attempts ADD COLUMN refusal_code TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 11;
