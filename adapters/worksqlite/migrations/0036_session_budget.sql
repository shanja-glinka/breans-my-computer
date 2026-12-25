-- Work state schema, version 36 (IMPL-072 A2, D-148 items 1 and 3: the budget of the session of a task and the decision of the cooperator). Only
-- columns are added, and a local migration is never undone: a build that predates this step refuses a database at version 36, so the host copies the
-- database file before it applies the step (migrate.go). A row written before keeps empty values: no policy, no mark, no measured size.

-- The policy the cooperator chose with session_policy for a session of a task of a member at its budget: '' (hold, as 'pause'), 'renew' or 'pause'.
ALTER TABLE works ADD COLUMN session_policy TEXT NOT NULL DEFAULT '' CHECK (session_policy IN ('', 'renew', 'pause'));

-- The mark of renew_session: the next turn of the task opens a new session (work.Item.RenewSession).
ALTER TABLE items ADD COLUMN renew_session INTEGER NOT NULL DEFAULT 0 CHECK (renew_session IN (0, 1));

-- The size of the context of the turn as its CLI measured it at its last call to the model, in tokens; 0 when it reported none.
ALTER TABLE attempts ADD COLUMN context_tokens INTEGER NOT NULL DEFAULT 0 CHECK (context_tokens >= 0);

-- Why the attempt opened a new session where the session of its task could have gone on: '', 'requested' or 'limit' (work.Snapshot.SessionRenewed).
ALTER TABLE attempt_snapshots ADD COLUMN session_renewed TEXT NOT NULL DEFAULT '' CHECK (session_renewed IN ('', 'requested', 'limit'));

PRAGMA user_version = 36;
