-- When a record came to hold its downstream account (created, adopted or linked). Unlike updated_at
-- a later change of state does not move it, so "which record holds this account now" stays true.
ALTER TABLE accounts ADD COLUMN held_since INTEGER NOT NULL DEFAULT 0;

-- Existing rows: when a step created the account, else the last change, the best that is on record.
UPDATE accounts SET held_since = COALESCE((
    SELECT MIN(s.completed_at) FROM steps s JOIN runs r ON r.id = s.run_id
    WHERE r.party_id = accounts.party_id AND s.connector = accounts.connector AND s.external_id = accounts.external_id
      AND s.op = 'create_account' AND s.state = 'done' AND s.completed_at > 0), updated_at);
