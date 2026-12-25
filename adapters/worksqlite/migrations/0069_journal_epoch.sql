-- The journal epoch of this database (IMPL-084 phase 4-H3). The provenance records of a work are keyed by the journal epoch they were
-- written under, and every database used to share the constant 1. Now each database carries its own epoch, created with it: a
-- fresh database draws a random epoch from 1 to 2147483646, so no record of another database matches this one. A database that
-- already holds journal events keeps epoch 1, because the records it wrote before this step are keyed by 1 and are never rewritten.
-- The row is fixed: the triggers below refuse an insert, an update and a delete.
CREATE TABLE journal_epoch (
    id    INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    epoch INTEGER NOT NULL CHECK (epoch >= 1)
) STRICT;

INSERT INTO journal_epoch (id, epoch)
SELECT 1, CASE WHEN EXISTS (SELECT 1 FROM events) THEN 1 ELSE (random() & 2147483647) % 2147483646 + 1 END;

CREATE TRIGGER journal_epoch_fixed_insert BEFORE INSERT ON journal_epoch
BEGIN
    SELECT RAISE(ABORT, 'journal_epoch is fixed');
END;

CREATE TRIGGER journal_epoch_fixed_update BEFORE UPDATE ON journal_epoch
BEGIN
    SELECT RAISE(ABORT, 'journal_epoch is fixed');
END;

CREATE TRIGGER journal_epoch_fixed_delete BEFORE DELETE ON journal_epoch
BEGIN
    SELECT RAISE(ABORT, 'journal_epoch is fixed');
END;

PRAGMA user_version = 69;
