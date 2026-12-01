-- specs/084-policies. Company policies and their acknowledgement.
-- (010 is left to the asset register, specs/083, developed at the same time.)

CREATE TABLE policies (
    id          TEXT PRIMARY KEY,
    created_by  TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    archived_at INTEGER,             -- withdrawn: nobody is asked any more
    archived_by TEXT    NOT NULL DEFAULT ''
);

-- One published text with the audience it was published to. Immutable: a change is a new version.
CREATE TABLE policy_versions (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    id           TEXT    NOT NULL UNIQUE,
    policy_id    TEXT    NOT NULL REFERENCES policies (id),
    version      INTEGER NOT NULL CHECK (version > 0),
    title        TEXT    NOT NULL,
    body         TEXT    NOT NULL,
    sha256       TEXT    NOT NULL,   -- of title, a newline and body
    everyone     INTEGER NOT NULL,
    due_days     INTEGER NOT NULL,
    published_by TEXT    NOT NULL,
    published_at INTEGER NOT NULL,
    UNIQUE (policy_id, version)
);

-- The named groups of a version that is not for everyone.
CREATE TABLE policy_audiences (
    version_id TEXT NOT NULL REFERENCES policy_versions (id),
    kind       TEXT NOT NULL CHECK (kind IN ('team', 'department')),
    unit_id    TEXT NOT NULL,
    PRIMARY KEY (version_id, kind, unit_id)
);

-- Who is asked to acknowledge the current version, and by when. Derived from the audience and the
-- directory, so it changes as people join, move and leave; it is not the evidence.
CREATE TABLE policy_assignments (
    version_id   TEXT    NOT NULL REFERENCES policy_versions (id),
    person_id    TEXT    NOT NULL REFERENCES people (id),
    assigned_on  TEXT    NOT NULL,
    due_on       TEXT    NOT NULL,
    overdue_told INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (version_id, person_id)
);
CREATE INDEX policy_assignments_person ON policy_assignments (person_id);

-- The evidence (data class people-policy-acks): who, which exact content, when.
CREATE TABLE policy_acks (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    id         TEXT    NOT NULL UNIQUE,
    version_id TEXT    NOT NULL REFERENCES policy_versions (id),
    person_id  TEXT    NOT NULL REFERENCES people (id),
    sha256     TEXT    NOT NULL,
    due_on     TEXT    NOT NULL,
    acked_at   INTEGER NOT NULL,
    UNIQUE (version_id, person_id)
);
CREATE INDEX policy_acks_person ON policy_acks (person_id);

CREATE TABLE ack_guard (id INTEGER PRIMARY KEY CHECK (id = 1), open INTEGER NOT NULL);
INSERT INTO ack_guard (id, open) VALUES (1, 0);

-- These stop the service connection. A database administrator can drop them; the audit log's hash
-- chain also records each publication and acknowledgement with the content hash.
CREATE TRIGGER policy_acks_no_update BEFORE UPDATE ON policy_acks
BEGIN
    SELECT RAISE(ABORT, 'policy_acks is append-only');
END;

-- Deleting is possible only while the guard is open, which the service does in the same transaction
-- as an erasure or a retention purge and nowhere else.
CREATE TRIGGER policy_acks_no_delete BEFORE DELETE ON policy_acks
WHEN (SELECT open FROM ack_guard WHERE id = 1) = 0
BEGIN
    SELECT RAISE(ABORT, 'policy_acks is append-only');
END;

-- INSERT OR REPLACE would otherwise remove a row without firing the delete trigger.
CREATE TRIGGER policy_acks_no_replace BEFORE INSERT ON policy_acks
WHEN EXISTS (SELECT 1 FROM policy_acks WHERE id = NEW.id OR seq = NEW.seq OR (version_id = NEW.version_id AND person_id = NEW.person_id))
BEGIN
    SELECT RAISE(ABORT, 'policy_acks is append-only');
END;

CREATE TRIGGER policy_versions_no_update BEFORE UPDATE OF seq, id, policy_id, version, title, body, sha256, everyone, due_days, published_at ON policy_versions
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be changed');
END;

-- published_by alone may be rewritten, and only by an erasure.
CREATE TRIGGER policy_versions_publisher BEFORE UPDATE OF published_by ON policy_versions
WHEN NEW.published_by <> 'erased'
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be changed');
END;

CREATE TRIGGER policy_versions_no_delete BEFORE DELETE ON policy_versions
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be deleted');
END;

CREATE TRIGGER policy_versions_no_replace BEFORE INSERT ON policy_versions
WHEN EXISTS (SELECT 1 FROM policy_versions WHERE id = NEW.id OR seq = NEW.seq OR (policy_id = NEW.policy_id AND version = NEW.version))
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be replaced');
END;

CREATE TRIGGER policy_audiences_no_update BEFORE UPDATE ON policy_audiences
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be changed');
END;

CREATE TRIGGER policy_audiences_no_delete BEFORE DELETE ON policy_audiences
BEGIN
    SELECT RAISE(ABORT, 'a published policy version cannot be changed');
END;
