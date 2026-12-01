-- specs/072-oneonone-action-issues: which issue was made for a reference of the people module's
-- 1:1 action items. The reference is random and says nothing about a person or a meeting. The row
-- outlives the issue (issue_id becomes NULL), so a late retry never makes the issue again.
CREATE TABLE action_links (
    ref        TEXT PRIMARY KEY,
    issue_id   INTEGER REFERENCES issues (id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX action_links_issue ON action_links (issue_id);
