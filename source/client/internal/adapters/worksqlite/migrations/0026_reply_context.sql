-- The reply context of a message of a person (IMPL-071 П8, D-145). Only two columns are added with an empty default, and a local migration is
-- never undone: a build that predates this step refuses a database at version 26, so the host copies the database file before it
-- applies the step (migrate.go). A message written before it has none and loads the same state.

-- The chain of the quoted messages as the conversation froze it when it accepted the message, as JSON; empty for a message that is no
-- reply or was handed over without the block. It is written once, with the message.
ALTER TABLE messages ADD COLUMN reply TEXT NOT NULL DEFAULT '';

-- The id of the quoted message when the file is a reply resource: a file of the message the person replied to, held for this message.
-- Empty for a file the message carried itself.
ALTER TABLE message_files ADD COLUMN of_message TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 26;
