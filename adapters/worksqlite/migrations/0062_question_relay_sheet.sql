-- An internal handoff can carry a form for the representative to relay to the owner.
-- It is private on this question and moves through the usual sheet column only on
-- the separate public question. Preserve the existing check on normal sheets.
ALTER TABLE questions ADD COLUMN relay_sheet TEXT NOT NULL DEFAULT ''
    CHECK (relay_sheet = '' OR (json_valid(relay_sheet) AND json_type(relay_sheet) = 'object'
        AND length(CAST(relay_sheet AS BLOB)) <= 20480 AND addressed_to <> '' AND to_person = 0 AND options = '' AND sheet = ''));

PRAGMA user_version = 62;
