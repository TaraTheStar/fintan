-- SPDX-License-Identifier: AGPL-3.0-or-later
-- No table changes. From here a secret's value is sealed to what the secret
-- is for as well as to its row, and a program from before this would fail
-- to open one. The version makes it say that the database is newer than it
-- is.
SELECT 1;
