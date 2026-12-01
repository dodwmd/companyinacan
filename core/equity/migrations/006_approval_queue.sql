-- Grants and exercises waiting for can-core's approvals inbox (specs/076-equity-approvals,
-- core/modapproval). voters: who approved in the inbox, while the step here is still to be taken.
CREATE TABLE approval_queue (
  ref         TEXT PRIMARY KEY,
  kind        TEXT NOT NULL,
  item_id     TEXT NOT NULL,
  version     INTEGER NOT NULL DEFAULT 0,
  approval_id TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL,
  requester   TEXT NOT NULL DEFAULT '',
  manager     TEXT NOT NULL DEFAULT '',
  note        TEXT NOT NULL DEFAULT '',
  voters      TEXT NOT NULL DEFAULT '',
  retry_at    INTEGER NOT NULL DEFAULT 0,
  queued_at   INTEGER NOT NULL
);
CREATE UNIQUE INDEX approval_queue_open ON approval_queue (kind, item_id) WHERE status <> 'cancel';
CREATE INDEX approval_queue_due ON approval_queue (status, retry_at);
