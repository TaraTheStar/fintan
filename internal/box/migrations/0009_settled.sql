-- SPDX-License-Identifier: AGPL-3.0-or-later
-- No table changes. From here the private half of a person's key pair may be
-- sealed in a second way, which records that everything they said before
-- they had a key has been sealed. A program from before this would find a
-- key it cannot open and say only that; the version makes it say instead
-- that the database is newer than it is.
SELECT 1;
