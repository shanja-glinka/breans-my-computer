-- The generation of the folder binding of a work (IMPL-071 З5). It grows with every write of the folder: a new folder, a new mode, the
-- open or the cleanup of a box, a rebinding. A read-only terminal of the work reads it before it starts and after, and a shell
-- of an older generation is stopped. A row never written after this migration keeps generation 0.
ALTER TABLE work_folders ADD COLUMN generation INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 23;
