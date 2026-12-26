-- Work state schema, version 82 (D-246: the representative returns a result once).
--
-- The latest return of a part (work.PartReturn as JSON): who returned it, why, the condition or the words of the owner it rests on, and where in the
-- journal it stands. The limit of one return and the round of the board are counted from it, so it outlives the process. Empty for a part nobody
-- returned, as every row of an earlier build is.
ALTER TABLE items ADD COLUMN part_return TEXT NOT NULL DEFAULT ''
    CHECK (part_return = '' OR (json_valid(part_return) AND length(CAST(part_return AS BLOB)) <= 16384));

PRAGMA user_version = 82;
