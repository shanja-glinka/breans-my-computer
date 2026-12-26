ALTER TABLE role_tools ADD COLUMN foreign_command INTEGER CHECK (foreign_command IN (0, 1));

PRAGMA user_version = 78;
