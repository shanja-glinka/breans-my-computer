-- Work state schema, version 42 (IMPL-072 A2, D-148 item 3; the owner's requirement of 17 November): the budget of the session of a task and the share
-- of it at which the cooperator is told are settings of the work, no longer constants of the core. Only columns are added, and a local migration is
-- never undone: a build that predates this step refuses a database at version 42, so the host copies the database file before it applies the step
-- (migrate.go). A row written before keeps 0: the defaults of the domain (128 000 tokens, 70%), the values the core used before.

-- The budget of the session of a task, in tokens (work.Limits.SessionBudgetTokens); 0 while the work sets none.
ALTER TABLE works ADD COLUMN session_budget_tokens INTEGER NOT NULL DEFAULT 0
    CHECK (session_budget_tokens = 0 OR session_budget_tokens BETWEEN 16000 AND 1000000);
-- The share of the budget, in percent, at which the cooperator is told in advance (work.Limits.SessionPressurePercent); 0 while the work sets none.
ALTER TABLE works ADD COLUMN session_pressure_percent INTEGER NOT NULL DEFAULT 0
    CHECK (session_pressure_percent = 0 OR session_pressure_percent BETWEEN 30 AND 95);
-- The same settings for single participants of the work (work.Limits.SessionParticipants): the JSON list of
-- {participantId, budgetTokens, pressurePercent}, ordered by the participant id; '' while the work sets none. Its bounds and order are checked by the
-- domain on every write and again when the row is read.
ALTER TABLE works ADD COLUMN session_participants TEXT NOT NULL DEFAULT ''
    CHECK (session_participants = '' OR (json_valid(session_participants) AND json_type(session_participants) = 'array'));

PRAGMA user_version = 42;
