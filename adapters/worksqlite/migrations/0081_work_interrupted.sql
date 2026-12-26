-- Work state schema, version 81 (D-245: a turn that was cut off goes on by the facts of this computer).
--
-- A call of a tool is written before the tool starts, so a call an ended program left behind is seen after the restart. external says the call may
-- have changed something outside the copy of the Work. A row of an earlier build counts as external: that build did not say, and the attempts of
-- those rows have ended.
ALTER TABLE role_tool_calls ADD COLUMN external INTEGER NOT NULL DEFAULT 1 CHECK (external IN (0, 1));

-- The task that combines two finished parts (work.Item.MergeOf), and what it combines: both commits, the generation of the copy, the verifier that
-- waits and the files in dispute (work.ProjectMerge as JSON). Both are empty for every other task.
ALTER TABLE items ADD COLUMN merge_of TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN merge_pin TEXT NOT NULL DEFAULT '';

-- A refusal of the provider before any work (work.Attempt.IdleLimit), and the outcome the owner confirmed for an attempt whose run is not proved to
-- have ended yet (work.Attempt.ReconciledOutcome). Attempts of an earlier build have neither.
ALTER TABLE attempts ADD COLUMN idle_limit INTEGER NOT NULL DEFAULT 0 CHECK (idle_limit IN (0, 1));
ALTER TABLE attempts ADD COLUMN reconciled_outcome TEXT NOT NULL DEFAULT '' CHECK (reconciled_outcome IN ('', 'failed', 'limited'));

-- Going back to the previous program: it opens only the copy of the database made before this step. Should the columns be kept by hand, an open task
-- that combines two parts gets no folder there, and its group stays with an obstacle until its lead makes a new plan.

PRAGMA user_version = 81;
