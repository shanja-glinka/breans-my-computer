-- Whether Core announced that it knows the action schema coop2 and the resource of a work (IMPL-071, D-143, work_resources_v1). Only a column is
-- added with an empty default, and a local migration is never undone: a build that predates this step refuses a database at version 30, so the
-- host copies the database file before it applies the step (migrate.go). A work registered before it loads as one whose Core announced nothing,
-- until its next registration names the capability; the cooperator of such a work keeps schema coop1.
ALTER TABLE works ADD COLUMN resources INTEGER NOT NULL DEFAULT 0 CHECK (resources IN (0, 1));

PRAGMA user_version = 30;
