-- Work state schema, version 19 (IMPL-070 B5a, D-129: the tools of the roles on the owner's computer). Only tables are added, and
-- a local migration is never undone: a build that predates this step refuses a database at version 19, so the host copies the
-- database file before it applies the step (migrate.go). No existing table changes, so a database written before this step loads
-- the same states and the journal payloads of existing works encode as they did.

-- The tools of the roles of a work, as the assembly of its registration carried them: the tool as JSON in the form of
-- workrole.Tool, and its fingerprint (workrole.Tool.Fingerprint), which is what the owner allowed or refused. The set of a work is
-- replaced as a whole at each registration, so a work whose role no longer has a tool does not keep it.
CREATE TABLE role_tools (
    work_id  TEXT    NOT NULL,
    role_key TEXT    NOT NULL,
    position INTEGER NOT NULL,
    name     TEXT    NOT NULL,
    digest   TEXT    NOT NULL,
    tool     TEXT    NOT NULL,
    PRIMARY KEY (work_id, role_key, name)
) STRICT;

CREATE INDEX role_tools_by_digest ON role_tools (digest);

-- What the owner decided on this computer for the exact tool, by owner and fingerprint, never by work: an allowed command acts in
-- every work of the owner on this computer, and a changed command has another fingerprint and is asked again (D-129 item 3).
-- Only the terminal and the system window of this computer write it; the site cannot.
CREATE TABLE role_tool_allowances (
    owner_id      TEXT    NOT NULL,
    tool_digest   TEXT    NOT NULL,
    decision      TEXT    NOT NULL CHECK (decision IN ('allowed', 'refused')),
    decided_at_ms INTEGER NOT NULL,
    PRIMARY KEY (owner_id, tool_digest)
) STRICT;

-- The record of the calls of the tools: that a tool was called and how it ended. Never the output and never the values of the
-- arguments (D-129 item 6).
CREATE TABLE role_tool_calls (
    id                   INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    work_id              TEXT    NOT NULL,
    execution_request_id TEXT    NOT NULL,
    role_key             TEXT    NOT NULL,
    tool_name            TEXT    NOT NULL,
    tool_digest          TEXT    NOT NULL,
    outcome              TEXT    NOT NULL,
    called_at_ms         INTEGER NOT NULL
) STRICT;

PRAGMA user_version = 19;
