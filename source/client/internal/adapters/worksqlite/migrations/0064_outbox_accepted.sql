-- An execute response can close its attempt before the outbox ACK commits.
ALTER TABLE outbox ADD COLUMN accepted INTEGER NOT NULL DEFAULT 0 CHECK (accepted IN (0, 1));

PRAGMA user_version = 64;
