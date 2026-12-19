-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A repeat that skips: every second week, every third month. And a weekly
-- repeat on several days, so that one event covers Monday to Friday where
-- five would otherwise have to be kept in step by hand.
ALTER TABLE events ADD COLUMN every INTEGER NOT NULL DEFAULT 1;
-- The days of the week a weekly repeat falls on, comma separated: mon,wed,fri.
-- '' is the day the event first happens on.
ALTER TABLE events ADD COLUMN days TEXT NOT NULL DEFAULT '';
