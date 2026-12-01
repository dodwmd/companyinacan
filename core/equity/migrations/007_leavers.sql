-- People who are leaving or have left, as the people module's events say (specs/080-equity-leavers).
-- It changes no grant: it is what an authorised person is shown, and may dismiss. Opaque directory ids
-- and dates only.
CREATE TABLE leavers (
    party_id     TEXT PRIMARY KEY,
    state        TEXT NOT NULL CHECK (state IN ('leaving', 'left', 'stayed', 'erased')),
    leaving_on   TEXT NOT NULL DEFAULT '',  -- proposed last day; empty while not known, and once erased
    status_on    TEXT NOT NULL,             -- effective date of the last event applied (event order)
    event_at     INTEGER NOT NULL,          -- publish time of the last event applied (order within a day)
    revision     INTEGER NOT NULL DEFAULT 1, -- moves with every change of state or date
    dismissed_by TEXT,
    dismissed_at INTEGER,
    updated_at   INTEGER NOT NULL
);

-- Events already applied: a redelivery changes nothing.
CREATE TABLE leaver_events (
    event_id    TEXT PRIMARY KEY,
    party_id    TEXT NOT NULL,
    received_at INTEGER NOT NULL
);
CREATE INDEX leaver_events_party ON leaver_events (party_id);
