ALTER TABLE agent_post_grants ADD COLUMN read_own_profile INTEGER NOT NULL DEFAULT 0 CHECK (read_own_profile IN (0, 1));

PRAGMA user_version = 54;
