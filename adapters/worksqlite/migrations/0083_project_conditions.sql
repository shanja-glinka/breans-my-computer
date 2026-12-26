-- Project conditions extend the local decision journal without rewriting historical events.
ALTER TABLE work_creations ADD COLUMN project_source TEXT NOT NULL DEFAULT '';
ALTER TABLE works ADD COLUMN project_memory INTEGER NOT NULL DEFAULT 0 CHECK (project_memory IN (0, 1));
ALTER TABLE work_decisions ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN condition_key TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN basis TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN quote TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN source_work_id TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN source_title TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE work_decisions ADD COLUMN roots TEXT NOT NULL DEFAULT '[]';
ALTER TABLE work_decisions ADD COLUMN removed_by TEXT NOT NULL DEFAULT '';
CREATE INDEX project_condition_scope ON work_decisions(owner_id, work_id, condition_key) WHERE kind = 'done_when';
PRAGMA user_version = 83;
