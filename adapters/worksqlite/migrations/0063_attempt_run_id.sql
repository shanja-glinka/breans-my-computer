-- The run that Core reported for an attempt (IMPL-083 phase 2, design D6): the local core waits for a change of the runs of its open
-- attempts, and it names each run by this id. Empty until Core reports one; the attempt's other columns are unchanged.
ALTER TABLE attempts ADD COLUMN run_id TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 63;
