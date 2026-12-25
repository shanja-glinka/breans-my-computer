ALTER TABLE messages ADD COLUMN source_sheet_id TEXT NOT NULL DEFAULT ''
    CHECK (source_sheet_id = '' OR source_sheet_id = reply_to_question_id);

PRAGMA user_version = 61;
