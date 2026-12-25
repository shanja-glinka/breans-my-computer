-- Work state schema, version 3 (IMPL-067 B4d). A work gains its review rounds, its participants gain roles and a
-- default role, the work gains its role policy, an item gains its role and its review links, and an attempt gains
-- the raw output of an invalid action and the snapshot frozen with it. The work folder of a work lives on this
-- computer only, in its own table. Every new column has a default that reads as "none", so a database written
-- before this step loads the same states and its journal and projection payloads stay as they were.

ALTER TABLE works ADD COLUMN max_review_rounds INTEGER NOT NULL DEFAULT 0;

ALTER TABLE participants ADD COLUMN default_role TEXT NOT NULL DEFAULT '';

-- The roles of a participant, in order. position is the position of the participant in the work.
CREATE TABLE participant_roles (
    work_id       TEXT    NOT NULL REFERENCES works (id),
    position      INTEGER NOT NULL,
    role_position INTEGER NOT NULL,
    role          TEXT    NOT NULL,
    PRIMARY KEY (work_id, position, role_position)
) STRICT;

-- The review and duty policy of the roles of a work, in order.
CREATE TABLE work_roles (
    work_id   TEXT    NOT NULL REFERENCES works (id),
    position  INTEGER NOT NULL,
    role_key  TEXT    NOT NULL,
    review_by TEXT    NOT NULL,
    duty      INTEGER NOT NULL CHECK (duty IN (0, 1)),
    PRIMARY KEY (work_id, position)
) STRICT;

ALTER TABLE items ADD COLUMN role        TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN review_of   TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN fix_of      TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN wait_detail TEXT NOT NULL DEFAULT '';

ALTER TABLE attempts ADD COLUMN raw_output TEXT NOT NULL DEFAULT '';

-- What an attempt sends to the executor, frozen when the attempt is scheduled and never updated (B4 N3). An
-- attempt written before this step has no row; it loads with the configuration revision of its work.
CREATE TABLE attempt_snapshots (
    work_id         TEXT    NOT NULL,
    attempt_id      TEXT    NOT NULL,
    config_revision TEXT    NOT NULL,
    role            TEXT    NOT NULL,
    with_schema     INTEGER NOT NULL CHECK (with_schema IN (0, 1)),
    context         TEXT    NOT NULL,
    PRIMARY KEY (work_id, attempt_id),
    FOREIGN KEY (work_id, attempt_id) REFERENCES attempts (work_id, id)
) STRICT;

-- The work folder of a work on this computer (D-113, N5). The path never leaves the computer: it is read only by the
-- local core. A work without a folder has mode none and an empty path. container_id is the id Core gave the
-- work, empty until it is known.
CREATE TABLE work_folders (
    work_id      TEXT NOT NULL PRIMARY KEY,
    path         TEXT NOT NULL,
    mode         TEXT NOT NULL CHECK (mode IN ('none', 'read', 'write')),
    container_id TEXT NOT NULL DEFAULT ''
) STRICT;

PRAGMA user_version = 3;
