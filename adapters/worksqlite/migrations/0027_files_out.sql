-- Whether Core announced that it takes the files of the texts of agents (IMPL-071 P7, work_files_out_v1). Only a column is added with an
-- empty default, and a local migration is never undone: a build that predates this step refuses a database at version 27, so the host copies
-- the database file before it applies the step (migrate.go). A work registered before it loads as one whose Core announced nothing, until its
-- next registration names the capability.
ALTER TABLE works ADD COLUMN files_out INTEGER NOT NULL DEFAULT 0 CHECK (files_out IN (0, 1));

PRAGMA user_version = 27;
