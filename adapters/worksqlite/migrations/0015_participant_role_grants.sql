-- Work state schema, version 15 (IMPL-067 A6). The table is additive: a missing grant row remains unknown, while a row
-- with an empty capabilities array is a known empty grant. Existing works are not backfilled.
CREATE TABLE participant_role_grants (
    work_id       TEXT    NOT NULL,
    position      INTEGER NOT NULL,
    grant_position INTEGER NOT NULL,
    role_key      TEXT    NOT NULL,
    workspace     TEXT    NOT NULL,
    capabilities  TEXT    NOT NULL,
    PRIMARY KEY (work_id, position, grant_position),
    UNIQUE (work_id, position, role_key),
    FOREIGN KEY (work_id, position) REFERENCES participants (work_id, position) ON DELETE CASCADE
);

PRAGMA user_version = 15;
