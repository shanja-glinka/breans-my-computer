-- The recipient a Telegram write names is kept with its grant from the moment the grant is recorded (IMPL-084 phase 4-T), so the sweep asks the
-- owner about an unknown write by the name of its recipient. The label is at most 64 runes, which is at most 256 bytes. A row written before
-- this column has an empty peer, and the sweep asks about its grant with the peer-less question.
ALTER TABLE role_tool_calls ADD COLUMN peer TEXT NOT NULL DEFAULT '' CHECK (length(CAST(peer AS BLOB)) <= 256);

PRAGMA user_version = 68;
