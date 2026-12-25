-- Work state schema, version 45 (IMPL-077 O2, review of 25 November): a part the representative accepts after it answered the person is
-- reported to the person by a report item. A part the representative hands out keeps the root task of the person it belongs to (answer_of),
-- fixed when it is created, and a report item keeps the root task whose answer it follows (report_of); both must survive a reload, or a
-- report reads back as an ordinary task that waits for the owner and the link of a check to its assignment is lost. A request to the
-- representative keeps the root task it is about (for_answer), from which a check handed out for it takes its assignment. Only columns are added,
-- and a local migration is never undone: a build that predates this step refuses a database at version 45, so the host copies the database
-- file before it applies the step (migrate.go). A row written before keeps '': no part of it is reported and no item of it is a report.

-- The root task of the person whose answer a report item follows (work.Item.ReportOf); '' for every other item.
ALTER TABLE items ADD COLUMN report_of TEXT NOT NULL DEFAULT '';
-- The root task of the person a part of the representative belongs to (work.Item.AnswerOf); '' for every other item.
ALTER TABLE items ADD COLUMN answer_of TEXT NOT NULL DEFAULT '';
-- The root task of the person a request to the representative is about, from the chain of the item it was sent from
-- (work.PeerMessage.ForAnswer); '' for every other message, and for a request of a build before this step: the check of such a
-- request belongs to an answer only when the representative has exactly one.
ALTER TABLE peer_messages ADD COLUMN for_answer TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 45;
