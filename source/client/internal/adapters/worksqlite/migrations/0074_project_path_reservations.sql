CREATE TABLE IF NOT EXISTS work_project_path_reservations (
    work_id   TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    attempt   TEXT NOT NULL,
    repo_dev  INTEGER NOT NULL,
    repo_ino  INTEGER NOT NULL,
    path      TEXT NOT NULL,
    PRIMARY KEY (work_id, attempt, path)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS work_project_path_reservations_repo
    ON work_project_path_reservations(repo_dev, repo_ino, work_id, path);

PRAGMA user_version = 74;
