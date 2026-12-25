-- A narrow owner-requested service-policy revision, committed with its local receipt and outbox.
-- The ordinary Work configuration and existing snapshots are unchanged until their own transitions.
ALTER TABLE works ADD COLUMN policy_registration TEXT NOT NULL DEFAULT '';
PRAGMA user_version = 14;
