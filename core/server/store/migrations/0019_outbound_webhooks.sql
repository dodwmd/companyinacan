-- Outbound webhooks (specs/081-outbound-webhooks). Their deliveries are rows of `deliveries` with
-- module_id 'webhook:<id>': no module has such an id, so the module dispatcher never takes them.
CREATE TABLE outbound_webhooks (
  id              TEXT PRIMARY KEY,
  name            TEXT NOT NULL,
  url             TEXT NOT NULL,
  events          TEXT NOT NULL, -- comma-separated event types
  secret_sealed   TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN ('enabled','disabled')),
  disabled_reason TEXT NOT NULL DEFAULT '',
  failures        INTEGER NOT NULL DEFAULT 0,
  retry_after     INTEGER NOT NULL DEFAULT 0,
  dropped         INTEGER NOT NULL DEFAULT 0,
  last_success_at INTEGER NOT NULL DEFAULT 0,
  last_failure_at INTEGER NOT NULL DEFAULT 0,
  last_error      TEXT NOT NULL DEFAULT '',
  created_by      TEXT NOT NULL,
  created_at      INTEGER NOT NULL
);
CREATE INDEX deliveries_module ON deliveries(module_id, status, next_attempt_at);
