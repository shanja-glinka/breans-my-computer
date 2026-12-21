ALTER TABLE agent_post_grants ADD COLUMN execute_own_tasks INTEGER NOT NULL DEFAULT 0 CHECK (execute_own_tasks IN (0, 1));

PRAGMA user_version = 51;
