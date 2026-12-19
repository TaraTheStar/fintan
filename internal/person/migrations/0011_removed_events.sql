-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A removed event is kept for a while so that its person can put it back:
-- a persona removes without an approval, and one talked into it by a page
-- would otherwise leave nothing to recover. '' is an event that is there.
ALTER TABLE events ADD COLUMN removed_at TEXT NOT NULL DEFAULT '';
