ALTER TABLE works ADD COLUMN engineer INTEGER NOT NULL DEFAULT 0 CHECK (engineer IN (0, 1));
ALTER TABLE items ADD COLUMN replaces TEXT NOT NULL DEFAULT '';
ALTER TABLE attempt_snapshots ADD COLUMN project_read INTEGER NOT NULL DEFAULT 0 CHECK (project_read IN (0, 1));

PRAGMA user_version = 80;
