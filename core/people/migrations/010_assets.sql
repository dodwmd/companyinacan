-- Equipment and asset register (specs/083-assets). Class people-assets: who holds or held what.
-- One row is one item; a licence seat is one item. No licence keys or passwords belong here.
CREATE TABLE assets (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    id         TEXT    NOT NULL UNIQUE,
    category   TEXT    NOT NULL CHECK (category IN ('laptop', 'phone', 'tablet', 'monitor', 'licence', 'access', 'other')),
    name       TEXT    NOT NULL,
    tag        TEXT    NOT NULL DEFAULT '',
    serial     TEXT    NOT NULL DEFAULT '',
    retired_on TEXT    NOT NULL DEFAULT '',
    retired_by TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    created_by TEXT    NOT NULL
);
CREATE UNIQUE INDEX assets_tag ON assets (tag) WHERE tag <> '';

-- The assignment history. A row is opened, then closed once. person_id is NULL after the holder
-- was erased: the item's history stays, without the person.
CREATE TABLE asset_assignments (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    id          TEXT    NOT NULL UNIQUE,
    asset_id    TEXT    NOT NULL REFERENCES assets (id),
    person_id   TEXT REFERENCES people (id),
    assigned_on TEXT    NOT NULL,
    assigned_by TEXT    NOT NULL,
    returned_on TEXT    NOT NULL DEFAULT '',
    returned_by TEXT    NOT NULL DEFAULT '',
    outcome     TEXT    NOT NULL DEFAULT '' CHECK (outcome IN ('', 'returned', 'not_returned'))
);
-- at most one open assignment per item
CREATE UNIQUE INDEX asset_assignments_open ON asset_assignments (asset_id) WHERE returned_on = '';
CREATE INDEX asset_assignments_asset ON asset_assignments (asset_id, seq);
CREATE INDEX asset_assignments_person ON asset_assignments (person_id, returned_on);

-- A closed row keeps what it says. Erasure still empties person_id and the recording actors.
CREATE TRIGGER asset_assignments_closed_once BEFORE UPDATE OF asset_id, assigned_on, returned_on, outcome ON asset_assignments
WHEN OLD.returned_on <> ''
BEGIN
    SELECT RAISE(ABORT, 'a closed asset assignment cannot be changed');
END;
