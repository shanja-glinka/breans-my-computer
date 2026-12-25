ALTER TABLE local_factory_receipts ADD COLUMN created_at_ms INTEGER NOT NULL DEFAULT 0;
CREATE INDEX local_factory_work_creation_time ON local_factory_receipts (created_at_ms, owner_id)
    WHERE kind = 'work';
PRAGMA user_version = 55;
