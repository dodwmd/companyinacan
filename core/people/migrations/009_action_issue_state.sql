-- specs/072-oneonone-action-issues, follow-up.
-- held_ref: the reference set aside while a link typed by hand replaces a request that was never
-- confirmed; clearing the link puts it back, so asking again cannot make a second issue.
-- work_refused: the tracker said definitely that it made nothing for the reference.
-- asked_assignee, asked_due: what the last request asked for, applied to the item when an issue
-- whose answer was lost is found again.
ALTER TABLE action_items ADD COLUMN held_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE action_items ADD COLUMN work_refused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE action_items ADD COLUMN asked_assignee TEXT NOT NULL DEFAULT '';
ALTER TABLE action_items ADD COLUMN asked_due TEXT NOT NULL DEFAULT '';
