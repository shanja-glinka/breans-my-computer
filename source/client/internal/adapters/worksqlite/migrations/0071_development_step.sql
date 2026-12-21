-- Only a newly registered team or an explicit team update supplies the development stages.
ALTER TABLE work_roles ADD COLUMN development_step TEXT NOT NULL DEFAULT ''
    CHECK (development_step IN ('', 'plan', 'build', 'verify'));

ALTER TABLE attempt_snapshots ADD COLUMN development INTEGER NOT NULL DEFAULT 0
    CHECK (development IN (0, 1));

PRAGMA user_version = 71;
