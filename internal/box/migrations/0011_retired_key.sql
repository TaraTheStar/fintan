-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A person's key pair is replaced by one with ML-KEM beside X25519 at the
-- first unlock that finds the old kind. What was sealed to the old pair is
-- sealed again to the new one then, and until that has finished the old
-- private half is kept here, sealed under the data key as the new one is,
-- so that an unlock cut short goes on from where it stopped. It is emptied
-- once nothing is left that needs it.
ALTER TABLE person_keys ADD COLUMN retired_sealed BLOB;
