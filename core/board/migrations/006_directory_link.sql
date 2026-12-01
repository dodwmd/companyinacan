-- The directory link (specs/077-board-directory-link): separation of duties compares persons as
-- well as accounts.

-- The person who recorded a register entry, when it was known: nobody attests their own entry
-- through another account linked to them later. Empty for older entries.
ALTER TABLE register_entries ADD COLUMN recorded_person TEXT NOT NULL DEFAULT '';
CREATE TRIGGER register_recorder_frozen BEFORE UPDATE OF recorded_person ON register_entries
WHEN NEW.recorded_person != OLD.recorded_person
BEGIN SELECT RAISE(ABORT, 'statutory registers are append-only: record a correcting entry'); END;

-- The account behind a staged secret vote, so that one account casts one ballot even if it is linked
-- to another person while voting is open. Like the rest of the staging it is deleted when voting
-- closes.
ALTER TABLE receipt_staging ADD COLUMN account TEXT NOT NULL DEFAULT '';
