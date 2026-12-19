-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A run of a task works with nobody signed in, so it cannot be sealed with
-- its person's data key, which the box does not then hold. It is sealed
-- with a key of its own, and that key is kept here sealed to its person's
-- public key: the box can write a run and, once the run is over, cannot
-- read it back. NULL is a conversation sealed with the data key itself.
ALTER TABLE conversations ADD COLUMN key_sealed BLOB;
