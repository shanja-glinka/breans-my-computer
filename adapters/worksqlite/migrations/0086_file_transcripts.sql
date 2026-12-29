ALTER TABLE message_files ADD COLUMN voice_duration_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE message_files ADD COLUMN voice_own INTEGER NOT NULL DEFAULT 0 CHECK (voice_own IN (0,1));

-- IMPL-142 (D-270): the text of a sound file of the work, once for the whole team. It never leaves the computer. lease is the generation of
-- the one recognition that runs now.
CREATE TABLE file_transcripts (
    work_id      TEXT    NOT NULL,
    file_id      TEXT    NOT NULL,
    state        TEXT    NOT NULL CHECK (state IN ('working', 'done', 'failed')),
    text         TEXT    NOT NULL DEFAULT '',
    language     TEXT    NOT NULL DEFAULT '',
    model        TEXT    NOT NULL DEFAULT '',
    processed_ms INTEGER NOT NULL DEFAULT 0,
    reason       TEXT    NOT NULL DEFAULT '',
    lease        TEXT    NOT NULL DEFAULT '',
    lease_until  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (work_id, file_id),
    FOREIGN KEY (work_id, file_id) REFERENCES message_files (work_id, id) ON DELETE CASCADE,
    CHECK ((state = 'done') = (text <> '')),
    CHECK ((state = 'failed') = (reason <> '')),
    CHECK ((state = 'working') = (lease <> ''))
) STRICT;

PRAGMA user_version = 86;
