-- Work state schema, version 4 (IMPL-067 B4d). A local secret table. It holds the salt of the folder tokens: the
-- fingerprint of a registration names the work folder only by a keyed hash of its real path, so neither a command
-- receipt nor a log line carries the path (the path itself lives in work_folders alone). The salt never leaves this
-- computer and is created on first use.

CREATE TABLE local_secrets (
    name  TEXT NOT NULL PRIMARY KEY,
    value BLOB NOT NULL
) STRICT;

PRAGMA user_version = 4;
