-- specs/079-hire-leave: people the directory reported as having left, so that the open issues still
-- assigned to them can be listed for a person to reassign. party_id is the directory's opaque id.
-- subject_ref is the truncated SHA-256 of the account the directory linked to that person, as
-- person.offboarded.v1 carries it. It is emptied (with left_on) once the row is dismissed or the
-- person erased; the row stays, so that a redelivered event does not bring it back.
CREATE TABLE leavers (
    party_id    TEXT PRIMARY KEY,
    subject_ref TEXT NOT NULL DEFAULT '',
    left_on     TEXT NOT NULL DEFAULT '',
    received_at INTEGER NOT NULL
);
