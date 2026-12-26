-- The works whose commands were registered without Core saying who wrote them: an earlier program knew no consent, so the commands of other
-- people were withheld from it. This program reads the commands of these works again.
CREATE TABLE IF NOT EXISTS role_tools_refresh (
    work_id TEXT NOT NULL PRIMARY KEY REFERENCES works (id) ON DELETE CASCADE
) STRICT;
INSERT OR IGNORE INTO role_tools_refresh (work_id) SELECT id FROM works WHERE local_only = 0;

PRAGMA user_version = 79;
