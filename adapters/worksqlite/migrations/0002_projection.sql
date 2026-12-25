-- Work state schema, version 2 (IMPL-067 B3b). Every event gains the canonical JSON payload of the entities its
-- transition changed, the time it was written and the digest of its stored bytes. A work gains the sequence Core
-- confirmed for its push and the projection state. Journals written before this step keep an empty payload and an
-- empty digest; they are never backfilled, and a push that reaches one of them writes a projection baseline.

ALTER TABLE events ADD COLUMN at      TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN payload TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN digest  TEXT NOT NULL DEFAULT '';

ALTER TABLE works ADD COLUMN pushed_seq       INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN projection_state TEXT    NOT NULL DEFAULT '';

PRAGMA user_version = 2;
