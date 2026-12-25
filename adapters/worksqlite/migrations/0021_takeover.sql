-- Work state schema, version 21 (IMPL-071, D-138: a task whose review rounds are used up goes to the role that takes it over).
-- Two columns are added to existing tables and a local migration is never undone: a build that predates this step refuses a
-- database at version 21, so the host copies the database file before it applies the step (migrate.go). A database written before
-- this step loads the same states: no role takes over, and no item is a take-over fix.

-- The role that takes a task of this role over once its review rounds are used up (work.RoleSpec.TakeoverBy); empty for a role
-- that no one takes over.
ALTER TABLE work_roles ADD COLUMN takeover_by TEXT NOT NULL DEFAULT '';

-- The fix item the core created for a take-over (work.Item.Takeover): 1 for it, 0 for every other item.
ALTER TABLE items ADD COLUMN takeover INTEGER NOT NULL DEFAULT 0 CHECK (takeover IN (0, 1));

PRAGMA user_version = 21;
