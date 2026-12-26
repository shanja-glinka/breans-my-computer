ALTER TABLE results ADD COLUMN to_person INTEGER NOT NULL DEFAULT 0 CHECK (to_person IN (0, 1));

PRAGMA user_version = 77;
