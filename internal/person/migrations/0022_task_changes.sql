-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A proposal can be a change to a task there is. The row holds the whole
-- task as it would be, never only what differs, so what is approved is what
-- was filed.

-- The task it would change, or 0 for a proposal of a new one.
ALTER TABLE task_proposals ADD COLUMN task INTEGER NOT NULL DEFAULT 0;
-- A digest of that task as it was when the change was proposed. A task that
-- no longer matches has moved on, and the change cannot be approved.
ALTER TABLE task_proposals ADD COLUMN basis TEXT NOT NULL DEFAULT '';
