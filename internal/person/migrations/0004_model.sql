-- The model a conversation is answered by, as its name at the endpoint.
-- Empty is the box's default, so a conversation follows the default when the
-- operator changes it, and a model taken off the list falls back to it.
ALTER TABLE conversations ADD COLUMN model TEXT NOT NULL DEFAULT '';

-- Which model wrote an answer, as the page called it at the time. Empty on
-- anything but an answer, and on answers from before this was kept.
ALTER TABLE messages ADD COLUMN model TEXT NOT NULL DEFAULT '';
