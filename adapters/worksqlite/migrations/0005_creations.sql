-- Work state schema, version 5 (IMPL-067 B5a). The memo of the creation attempt Core asked of this computer for a work:
-- the host builds the local work from an assembly revision once per work id, registers it as the success of the
-- attempt, and marks it abandoned when Core closes the attempt. A work is never deleted: abandoned is a marker, and a
-- new attempt on this computer returns the work to open with the same revision. direct is 1 when the creation
-- itself drives the registration (the work existed before the attempt, so no register request waits in the outbox).

CREATE TABLE work_creations (
    work_id  TEXT    NOT NULL PRIMARY KEY,
    attempt  INTEGER NOT NULL CHECK (attempt > 0),
    revision TEXT    NOT NULL,
    state    TEXT    NOT NULL CHECK (state IN ('open', 'registered', 'abandoned')),
    direct   INTEGER NOT NULL CHECK (direct IN (0, 1))
) STRICT;

PRAGMA user_version = 5;
