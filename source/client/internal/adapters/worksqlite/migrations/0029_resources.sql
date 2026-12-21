-- Work state schema, version 29 (IMPL-071, D-143: the copy of the project is a resource of the work). Only tables are added, and a local
-- migration is never undone: a build that predates this step refuses a database at version 29, so the host copies the database file
-- before it applies the step (migrate.go). A work without a row reads as a work without a resource, and its journal encodes as before.

-- The record of the copy of a work (work.Resource): its state and generation, the facts of the copy on this computer (the path and the git
-- directory never leave it; the identities are the device and the inode, kept as the signed integer of the same bits), the block of the
-- folder, the last operation and the setting that takes the copy away when the work is finished.
CREATE TABLE work_resource (
    work_id      TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    kind         TEXT    NOT NULL,
    generation   INTEGER NOT NULL,
    state        TEXT    NOT NULL CHECK (state IN ('active', 'releasing', 'opening', 'released')),
    path         TEXT    NOT NULL,
    git_dir      TEXT    NOT NULL,
    branch       TEXT    NOT NULL,
    base_commit  TEXT    NOT NULL,
    repo_dev     INTEGER NOT NULL,
    repo_ino     INTEGER NOT NULL,
    dir_dev      INTEGER NOT NULL,
    dir_ino      INTEGER NOT NULL,
    blocked      TEXT    NOT NULL DEFAULT '',
    op_id        TEXT    NOT NULL DEFAULT '',
    op_kind      TEXT    NOT NULL DEFAULT '',
    op_outcome   TEXT    NOT NULL DEFAULT '',
    op_reason    TEXT    NOT NULL DEFAULT '',
    auto_release INTEGER NOT NULL DEFAULT 0 CHECK (auto_release IN (0, 1))
) STRICT;

-- The reserves of the terminal of a work (D-143, the shell reserve): one row per start of a shell, kept apart from the journal because the
-- host reports their outcome. The state is reserved, live, closed, cancelled, revoking or unknown; a row of the last two kinds
-- stops the release until it is settled.
CREATE TABLE work_shell_reserves (
    work_id    TEXT    NOT NULL REFERENCES works (id),
    id         TEXT    NOT NULL,
    session    TEXT    NOT NULL,
    tmux       TEXT    NOT NULL,
    generation INTEGER NOT NULL,
    state      TEXT    NOT NULL CHECK (state IN ('reserved', 'live', 'closed', 'cancelled', 'revoking', 'unknown')),
    at_ms      INTEGER NOT NULL,
    PRIMARY KEY (work_id, id)
) STRICT;

PRAGMA user_version = 29;
