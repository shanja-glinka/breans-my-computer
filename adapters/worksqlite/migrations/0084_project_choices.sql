-- project_choices remembers a folder for a team request without reserving it for a work.
CREATE TABLE project_choices (
    request_id TEXT PRIMARY KEY NOT NULL CHECK (request_id <> ''),
    path       TEXT NOT NULL CHECK (path <> ''),
    chosen_at  INTEGER NOT NULL
);
PRAGMA user_version = 84;
