-- The provenance tables of migration 0066 lose the delivery phase prefix of IMPL-083 ("f5_") and get domain names (IMPL-084 phase 6, D-191).
-- SQLite keeps the trigger names on a table rename, so the append-only and fixed-floor triggers are recreated under the new names
-- with the same bodies. Only names change; no record moves.
DROP TRIGGER IF EXISTS f5_publication_provenance_no_update;
DROP TRIGGER IF EXISTS f5_publication_provenance_no_delete;
DROP TRIGGER IF EXISTS f5_publication_provenance_no_replace;
DROP TRIGGER IF EXISTS f5_publication_provenance_floor_fixed_insert;
DROP TRIGGER IF EXISTS f5_publication_provenance_floor_fixed_update;
DROP TRIGGER IF EXISTS f5_publication_provenance_floor_fixed_delete;

ALTER TABLE f5_publication_provenance RENAME TO publication_provenance;
ALTER TABLE f5_publication_provenance_floor RENAME TO publication_provenance_floor;

CREATE TRIGGER publication_provenance_no_update BEFORE UPDATE ON publication_provenance
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance is append-only');
END;

CREATE TRIGGER publication_provenance_no_delete BEFORE DELETE ON publication_provenance
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance is append-only');
END;

CREATE TRIGGER publication_provenance_no_replace BEFORE INSERT ON publication_provenance
WHEN EXISTS (SELECT 1 FROM publication_provenance p
             WHERE p.work_id = NEW.work_id AND p.journal_epoch = NEW.journal_epoch AND p.seq = NEW.seq)
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance is append-only');
END;

CREATE TRIGGER publication_provenance_floor_fixed_insert BEFORE INSERT ON publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance_floor is fixed');
END;

CREATE TRIGGER publication_provenance_floor_fixed_update BEFORE UPDATE ON publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance_floor is fixed');
END;

CREATE TRIGGER publication_provenance_floor_fixed_delete BEFORE DELETE ON publication_provenance_floor
BEGIN
    SELECT RAISE(ABORT, 'publication_provenance_floor is fixed');
END;

PRAGMA user_version = 70;
