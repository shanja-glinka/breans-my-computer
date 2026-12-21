-- Work state schema, version 12 (IMPL-067 F-024: the ambient reads the events of a range in parts, and the repeated failures
-- of the cooperator are reviewed by a member with a reviewing role). Only columns are added, and a local migration is never
-- undone: a build that predates this step refuses a database at version 12, so the host copies the database file before it
-- applies the step (migrate.go). Every column defaults to zero or the empty string, which reads as "no event shown" and "no
-- review in this episode", so a database written before this step loads the same state, and the journal payloads of existing
-- works encode as they did (neither the snapshot of an attempt nor these fields of the progress are in the payload).

-- The last event of the range of an observation that the layer of the attempt listed, every earlier one listed too
-- (work.Snapshot.EventsUpTo); it counts as studied only when the attempt ended without a failure.
ALTER TABLE attempt_snapshots ADD COLUMN events_up_to INTEGER NOT NULL DEFAULT 0;

-- The review of the episode of failures of the cooperator (work.CoopProgress.ReviewItem, ReviewPrep, Escalated): the review
-- item, the observation the ambient prepares for it, and whether the episode went to the person.
ALTER TABLE work_progress ADD COLUMN review_item TEXT    NOT NULL DEFAULT '';
ALTER TABLE work_progress ADD COLUMN review_prep TEXT    NOT NULL DEFAULT '';
ALTER TABLE work_progress ADD COLUMN escalated   INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 12;
