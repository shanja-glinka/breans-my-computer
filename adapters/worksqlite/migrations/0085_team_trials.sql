-- work_team_trials keeps one immutable trial identity per Work and the tree accepted by its original task.
CREATE TABLE work_team_trials (
    work_id TEXT PRIMARY KEY NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    trial_of TEXT NOT NULL CHECK (trial_of <> '' AND trial_of <> work_id),
    trial_draft TEXT NOT NULL CHECK (trial_draft <> ''),
    trial_source TEXT NOT NULL CHECK (trial_source <> ''),
    trial_attempt INTEGER NOT NULL CHECK (trial_attempt > 0),
    accepted_tree TEXT NOT NULL CHECK (accepted_tree = '' OR (length(accepted_tree) = 64 AND accepted_tree NOT GLOB '*[^a-f0-9]*')),
    UNIQUE (trial_draft, trial_attempt)
);
PRAGMA user_version = 85;
