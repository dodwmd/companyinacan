-- specs/072-oneonone-action-issues. work_ref is the random reference under which an issue was
-- asked of the work tracker for this action item: set before the call, so that a repeat can never
-- make a second issue. Empty for items never sent (and for links typed in by hand).
-- (007 is taken by another change.)
ALTER TABLE action_items ADD COLUMN work_ref TEXT NOT NULL DEFAULT '';
