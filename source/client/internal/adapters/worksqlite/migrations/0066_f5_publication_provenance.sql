-- The provenance of the journal positions of a work that carry F5 publication facts (IMPL-083 phase 5 §6 W). One record per
-- position, written in the transaction that writes the event, so a replay sends the same execution request and source the
-- event was written with. The table is append-only: the triggers below refuse an update, a delete and a second insert of a
-- position, so INSERT OR REPLACE cannot replace a record either (its delete does not fire the delete trigger without
-- recursive_triggers, but the insert trigger runs before the replace). A repeat is checked by the store before it inserts.
CREATE TABLE f5_publication_provenance (
    work_id              TEXT    NOT NULL,
    journal_epoch        INTEGER NOT NULL,
    seq                  INTEGER NOT NULL,
    execution_request_id TEXT    NOT NULL DEFAULT '',
    traceparent          TEXT    NOT NULL DEFAULT '',
    source_kind          TEXT    NOT NULL,
    source_id            TEXT    NOT NULL DEFAULT '',
    created_at           TEXT    NOT NULL,
    PRIMARY KEY (work_id, journal_epoch, seq)
);

CREATE TRIGGER f5_publication_provenance_no_update BEFORE UPDATE ON f5_publication_provenance
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance is append-only');
END;

CREATE TRIGGER f5_publication_provenance_no_delete BEFORE DELETE ON f5_publication_provenance
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance is append-only');
END;

CREATE TRIGGER f5_publication_provenance_no_replace BEFORE INSERT ON f5_publication_provenance
WHEN EXISTS (SELECT 1 FROM f5_publication_provenance p
             WHERE p.work_id = NEW.work_id AND p.journal_epoch = NEW.journal_epoch AND p.seq = NEW.seq)
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance is append-only');
END;

-- The last position of each work that was written before the records existed. A position above it always has a record, so
-- a push refuses an event above the floor that has none (IMPL-083 phase 5 S01); a work without a row has floor 0. The floor is
-- written once here and never changes.
CREATE TABLE f5_publication_provenance_floor (
    work_id     TEXT    NOT NULL PRIMARY KEY,
    through_seq INTEGER NOT NULL CHECK (through_seq >= 0)
) STRICT;

INSERT INTO f5_publication_provenance_floor (work_id, through_seq) SELECT work_id, MAX(seq) FROM events GROUP BY work_id;

CREATE TRIGGER f5_publication_provenance_floor_fixed_insert BEFORE INSERT ON f5_publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance_floor is fixed');
END;

CREATE TRIGGER f5_publication_provenance_floor_fixed_update BEFORE UPDATE ON f5_publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance_floor is fixed');
END;

CREATE TRIGGER f5_publication_provenance_floor_fixed_delete BEFORE DELETE ON f5_publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'f5_publication_provenance_floor is fixed');
END;

PRAGMA user_version = 66;
