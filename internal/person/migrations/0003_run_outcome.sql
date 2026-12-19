-- How a run of a task ended, for the list of its past runs: said (it had
-- something to tell its person), quiet (it reported nothing), failed, or
-- stopped by its person. Empty for an ordinary conversation, and for a run
-- from before this was kept.
ALTER TABLE conversations ADD COLUMN outcome TEXT NOT NULL DEFAULT '';
