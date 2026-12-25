-- D-212. Stored locally beside the journal, so the exact planning cursor and
-- the effects of a turn advance together or neither does.
CREATE TABLE work_projects (
    work_id TEXT NOT NULL PRIMARY KEY REFERENCES works (id) ON DELETE CASCADE,
    ledger TEXT NOT NULL CHECK (json_valid(ledger))
) STRICT;

PRAGMA user_version = 72;
