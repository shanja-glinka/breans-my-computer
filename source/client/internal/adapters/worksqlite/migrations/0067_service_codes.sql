-- The owner's question about an unknown Telegram write is answered with one of its offered answers only (work.Question.Choice), and a line of
-- the representative for the owner, a question or a peer message, carries a service code: the word of the line and its named values, from which a
-- client shows the words of its own language (work.Question.ServiceAction, ServiceParams). The code is written once with the row, as the text is.
-- Without the column a restart would read the question back as one that any text answers, and the receipt lines back as plain text.
ALTER TABLE questions ADD COLUMN choice INTEGER NOT NULL DEFAULT 0 CHECK (choice IN (0, 1));
ALTER TABLE questions ADD COLUMN service_action TEXT NOT NULL DEFAULT '' CHECK (length(CAST(service_action AS BLOB)) <= 32);
ALTER TABLE questions ADD COLUMN service_params TEXT NOT NULL DEFAULT ''
    CHECK (service_params = '' OR (json_valid(service_params) AND json_type(service_params) = 'array' AND length(CAST(service_params AS BLOB)) <= 4096));
ALTER TABLE peer_messages ADD COLUMN service_action TEXT NOT NULL DEFAULT '' CHECK (length(CAST(service_action AS BLOB)) <= 32);
ALTER TABLE peer_messages ADD COLUMN service_params TEXT NOT NULL DEFAULT ''
    CHECK (service_params = '' OR (json_valid(service_params) AND json_type(service_params) = 'array' AND length(CAST(service_params AS BLOB)) <= 4096));

PRAGMA user_version = 67;
