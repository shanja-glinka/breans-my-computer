-- Work state schema, version 32 (IMPL-072, D-148: the handoff of a task). Only two columns are added, and a local migration is never undone: a build
-- that predates this step refuses a database at version 32, so the host copies the database file before it applies the step (migrate.go). An attempt
-- without a handoff keeps the empty text and reads as one that left none, and the journal of events encodes as before.

-- The handoff the participant left when it ended the attempt (work.Handoff) as one JSON object, or '' for none. It is derived data of that participant,
-- never a source: the journal of the work stays the record. The bound holds the largest handoff of the domain (work.MaxHandoffBytes of text) whose every
-- character JSON writes as a six-byte escape, with the names of its fields.
ALTER TABLE attempts ADD COLUMN handoff TEXT NOT NULL DEFAULT '' CHECK (length(CAST(handoff AS BLOB)) <= 65536);

-- Whether Core announced that it knows the action schemas v3 and coop4 (work_handoff_v1). Like works.decisions it is only ever set, and a work registered
-- before this step loads as one whose Core announced nothing, until its next registration names the capability.
ALTER TABLE works ADD COLUMN handoff INTEGER NOT NULL DEFAULT 0 CHECK (handoff IN (0, 1));

PRAGMA user_version = 32;
