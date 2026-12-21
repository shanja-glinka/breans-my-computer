ALTER TABLE works ADD COLUMN local_only INTEGER NOT NULL DEFAULT 0 CHECK (local_only IN (0, 1));
ALTER TABLE works ADD COLUMN local_cooperator_id TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_post_grants ADD COLUMN coordinate INTEGER NOT NULL DEFAULT 0 CHECK (coordinate IN (0, 1));

PRAGMA user_version = 49;
