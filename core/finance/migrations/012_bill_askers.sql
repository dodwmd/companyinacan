-- specs/074-supplier-bills, follow-up: everyone who asked for a bill's approval, as a JSON array of
-- account subjects like bills.editors. None of them may approve it, also when somebody else's
-- request is the one that is open.
ALTER TABLE bills ADD COLUMN askers TEXT NOT NULL DEFAULT '[]';
