-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A task that runs code in a container. Each of these is part of what its
-- person approved, and none is changed except behind a new approval.

-- '' runs no code. 'script' runs the text in script and nothing else.
-- 'shell' gives the persona a shell in the run's container.
ALTER TABLE tasks ADD COLUMN code TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN script TEXT NOT NULL DEFAULT '';
-- The hosts a run's container may reach, one to a line. They are fixed: a
-- run that meets another is refused it.
ALTER TABLE tasks ADD COLUMN hosts TEXT NOT NULL DEFAULT '';
-- 1 when the task has a directory of its own that its runs share. Without
-- it nothing a run writes is there for the next.
ALTER TABLE tasks ADD COLUMN keeps INTEGER NOT NULL DEFAULT 0;

-- The same, as a persona proposed them. The script is sealed as the prompt
-- is.
ALTER TABLE task_proposals ADD COLUMN code TEXT NOT NULL DEFAULT '';
ALTER TABLE task_proposals ADD COLUMN script TEXT NOT NULL DEFAULT '';
ALTER TABLE task_proposals ADD COLUMN hosts TEXT NOT NULL DEFAULT '';
ALTER TABLE task_proposals ADD COLUMN keeps INTEGER NOT NULL DEFAULT 0;
