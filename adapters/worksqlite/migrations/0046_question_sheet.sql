-- Work state schema, version 46 (IMPL-078, D-183: the window an agent opens for the person with a question). Only a column is added, and a
-- local migration is never undone: a build that predates this step refuses a database at version 46, so the host copies the database
-- file before it applies the step (migrate.go). A database written before this step loads the same states (a question opens no
-- window), and the journal payloads of existing works encode as they did.

-- The checked specification of the window a question for the person opens (work.Question.Sheet): the canonical JSON the runtime of the
-- asker wrote. The empty text is "none". It is written with the question, once, like its text and its offered answers. The database
-- holds what the work core accepts and nothing else (the core judges it when the question is asked, work.checkSheet): one JSON object of
-- at most 20480 bytes (work.MaxSheetBytes, the bound of the canonical form), on a question for the person (no participant as its addressee:
-- an empty addressee, or the representative that was named as one, to_person) and not together with offered answers (options). A row that
-- breaks it is refused by the database, so what is read back is always what a payload may carry (a bad text would otherwise travel on
-- as raw JSON in the journal and stop the projection of the work).
ALTER TABLE questions ADD COLUMN sheet TEXT NOT NULL DEFAULT ''
    CHECK (sheet = '' OR (json_valid(sheet) AND json_type(sheet) = 'object' AND length(CAST(sheet AS BLOB)) <= 20480 AND options = '' AND (addressed_to = '' OR to_person = 1)));

PRAGMA user_version = 46;
